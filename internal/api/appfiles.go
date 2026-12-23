package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/httpmw"
	"github.com/aurimasniekis/go-x/humakit"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/appfiles"
	"github.com/aurimasniekis/go-wisp/internal/auditlog"
	"github.com/aurimasniekis/go-wisp/internal/setup"
)

// The app's files (docs/ios-app.md, "Uploading" and "Downloading"): the check
// before an upload, the upload and the download. The operator in their path was
// checked before they run (scoped).

const (
	appUploadPattern   = "POST " + Prefix + "/app/{operator}/files"
	appDownloadPattern = "GET " + Prefix + "/app/{operator}/files/{file}"
	// appFileHeader carries what the app says about a file it uploads.
	appFileHeader = "X-Wisp-File"
	// appUploadIdle is how long an upload may go without a byte.
	appUploadIdle = time.Minute
	// appRetryUpload is when to try again after too many unsent files.
	appRetryUpload = time.Minute
)

// AppFileCheck asks whether an upload of this size would be let in.
type AppFileCheck struct {
	Size int64 `json:"size" minimum:"0" doc:"The Content-Length the upload would have"`
}

// appError is a refusal of the app's file routes: some of their statuses and
// codes are the app's own.
type appError struct {
	status       int
	code, detail string
	retry        time.Duration
}

func (e *appError) write(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	_ = (&apperr.Problem{Type: "about:blank", Title: http.StatusText(e.status), Status: e.status, Detail: e.detail,
		Code: apperr.Code(e.code), RetryAfter: e.retry}).Write(w)
}

// huma is the refusal as a Huma handler returns it.
func (e *appError) huma() error {
	// A problem of its own each time: the status and title are set on it.
	p := humakit.Problem(&apperr.Error{Code: apperr.Code(e.code), Message: e.detail, RetryAfter: e.retry})
	p.Status, p.Title = e.status, http.StatusText(e.status)
	return p
}

var (
	errAppTooLarge = &appError{status: http.StatusRequestEntityTooLarge, code: "too_large", detail: "the file is too large: the most is 20 MiB"}
	errAppNoLength = &appError{status: http.StatusLengthRequired, code: "length_required", detail: "send the file with its Content-Length"}
	errAppNotSetUp = &appError{status: http.StatusServiceUnavailable, code: "not_set_up", detail: "the setup has no source for the app"}
	errAppNoFiles  = &appError{status: http.StatusServiceUnavailable, code: "unavailable", detail: "files are off on this server"}
)

// appFileError maps the errors of internal/appfiles to the app's.
func (d *Deps) appFileError(err error) *appError {
	e := func(status int, code, detail string) *appError {
		return &appError{status: status, code: code, detail: detail}
	}
	switch {
	case errors.Is(err, appfiles.ErrUnknown):
		return e(http.StatusNotFound, "file_unknown", "no such file")
	case errors.Is(err, appfiles.ErrGone):
		return e(http.StatusGone, "file_gone", "the file was deleted")
	case errors.Is(err, appfiles.ErrMissing):
		d.Log.Warn("app: the file store is missing", "err", err)
		return e(http.StatusServiceUnavailable, "files_missing", "the server's file store is missing")
	case errors.Is(err, appfiles.ErrDiskFull):
		return e(http.StatusInsufficientStorage, "insufficient_storage", "the server's disk is nearly full")
	case errors.Is(err, appfiles.ErrTooMany):
		return &appError{status: http.StatusTooManyRequests, code: "rate_limited", detail: "too many files wait to be sent", retry: appRetryUpload}
	case errors.Is(err, appfiles.ErrBadFile):
		return e(http.StatusUnprocessableEntity, "bad_file", "the bytes aren't what this kind needs")
	case errors.Is(err, appfiles.ErrVoiceTooLong):
		return e(http.StatusUnprocessableEntity, "voice_too_long", "a voice message is at most 10 minutes")
	case errors.Is(err, appfiles.ErrTimeout), errors.Is(err, appfiles.ErrBroke):
		return e(http.StatusRequestTimeout, "upload_timeout", "the upload stopped or took too long")
	}
	d.Log.Error("app: files", "err", err)
	return e(http.StatusServiceUnavailable, "unavailable", "the file could not be handled")
}

// appUploadGate is what an upload and its check make sure of before the room
// for it: the size, the header and the setup.
func (d *Deps) appUploadGate(ctx context.Context, header string, size int64) (appfiles.Meta, *appError) {
	if size > appfiles.MaxBytes {
		return appfiles.Meta{}, errAppTooLarge
	}
	meta, err := appfiles.ParseMeta(header)
	if err != nil {
		return appfiles.Meta{}, &appError{status: http.StatusUnprocessableEntity, code: "validation_failed",
			detail: appFileHeader + ": " + err.Error()}
	}
	if d.AppFiles == nil {
		return appfiles.Meta{}, errAppNoFiles
	}
	sd, err := setup.Load(ctx, d.DB)
	if err != nil {
		d.Log.Warn("app: setup", "err", err)
		return appfiles.Meta{}, &appError{status: http.StatusServiceUnavailable, code: "unavailable", detail: "the setup can't be read"}
	}
	if _, ok := sd.Catalog.Source(appfiles.Source); !ok {
		return appfiles.Meta{}, errAppNotSetUp
	}
	return meta, nil
}

func registerAppFiles(a huma.API, d *Deps) {
	type checkIn struct {
		AppOperatorPath
		File string `header:"X-Wisp-File" doc:"The same header as the upload's: base64url without padding of a JSON object"`
		Body AppFileCheck
	}
	o := op("check-app-upload", http.MethodPost, "/app/{operator}/files/check",
		"Whether an upload of the iOS app would be let in now; the upload is POST /app/{operator}/files", "App")
	o.DefaultStatus = http.StatusNoContent
	huma.Register(a, o, func(ctx context.Context, in *checkIn) (*struct{}, error) {
		if _, e := d.appUploadGate(ctx, in.File, in.Body.Size); e != nil {
			return nil, e.huma()
		}
		if err := d.AppFiles.Check(ctx, in.Operator, in.Body.Size); err != nil {
			return nil, d.appFileError(err).huma()
		}
		return nil, nil
	})
}

// appUploadProgress ends an upload that stops sending, and keeps the server
// from reading what is left of one it refused: a client that still writes would
// lose the answer. It goes around authentication, whose refusals are answered
// before the body too.
func (d *Deps) appUploadProgress(next http.Handler) http.Handler {
	guarded := httpmw.ReadProgress(httpmw.WithReadIdle(cmp.Or(d.AppUploadIdle, appUploadIdle)))(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pattern, _ := limitsFor(r); pattern == appUploadPattern {
			guarded.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// appUpload keeps a file the app sends: the body is the file itself. It is a
// plain handler, so that the body is streamed to disk, and writes its audit
// event itself.
func (d *Deps) appUpload(w http.ResponseWriter, r *http.Request) {
	// What a panic leaves in the audit log.
	status := http.StatusInternalServerError
	if d.Audit != nil {
		defer func() {
			d.Audit.Request(r, "api", auditlog.Write{Action: "api.upload-app-file", Target: auditlog.Target(Prefix, r.URL.Path), Status: status})
		}()
	}
	refuse := func(e *appError) {
		status = e.status
		e.write(w)
	}
	// Go gives a request without the header a length of 0.
	if r.ContentLength < 0 || r.ContentLength == 0 && r.Header.Get("Content-Length") == "" {
		refuse(errAppNoLength)
		return
	}
	meta, e := d.appUploadGate(r.Context(), r.Header.Get(appFileHeader), r.ContentLength)
	if e != nil {
		refuse(e)
		return
	}
	operator := r.PathValue("operator")
	release, err := d.AppFiles.Admit(r.Context(), operator, r.ContentLength)
	if err != nil {
		refuse(d.appFileError(err))
		return
	}
	// Deferred: a panic gives the room back too.
	defer release()
	// The operator may have been removed while the body came in.
	var unknown error
	f, err := d.AppFiles.Save(r.Context(), operator, appfiles.Upload{Meta: meta, Declared: r.Header.Get("Content-Type"), Body: r.Body,
		Confirm: func(ctx context.Context) error {
			err := d.knownOperator(ctx, operator)
			if apperr.CodeOf(err) == apperr.CodeNotFound {
				unknown = err
			}
			return err
		}})
	if unknown != nil {
		refuse(&appError{status: http.StatusNotFound, code: string(apperr.CodeNotFound), detail: unknown.Error()})
		return
	}
	if err != nil {
		refuse(d.appFileError(err))
		return
	}
	status = http.StatusCreated
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(appFile(f))
}

// appDownload serves a file of the app, or one range of it. Its type is never
// the file's: the app takes that from the row.
func (d *Deps) appDownload(w http.ResponseWriter, r *http.Request) {
	if d.AppFiles == nil {
		errAppNoFiles.write(w)
		return
	}
	rec, f, err := d.AppFiles.Open(r.Context(), r.PathValue("operator"), r.PathValue("file"))
	if err != nil {
		d.appFileError(err).write(w)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("ETag", `"`+rec.ID+`"`)
	// Several ranges get the whole file.
	if strings.Contains(r.Header.Get("Range"), ",") {
		r = r.Clone(r.Context())
		r.Header.Del("Range")
	}
	http.ServeContent(w, r, "", time.Time{}, f)
}
