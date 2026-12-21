package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-wisp/internal/audiostore"
	"github.com/aurimasniekis/go-wisp/internal/obs"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/trace"
	"github.com/aurimasniekis/go-wisp/internal/voice"
)

var errNoVoice = apperr.New(apperr.CodeUnavailable, "voice is not running on this server")

// VoiceStatus is the state of text to speech and speech to text.
type VoiceStatus struct {
	TTS voice.Side `json:"tts"`
	STT voice.Side `json:"stt"`
	// Providers are the providers this build has.
	Providers struct {
		TTS []string `json:"tts"`
		STT []string `json:"stt"`
	} `json:"providers"`
	// SystemLines are what she says when a side is down, and whether each is
	// recorded in the current voice.
	SystemLines []SystemLine `json:"system_lines"`
}

// SystemLine is a system line and its recording.
type SystemLine struct {
	Name string `json:"name"`
	Text string `json:"text"`
	// Line is the recorded take's id; empty plays a built-in tone instead.
	Line  string `json:"line,omitempty"`
	Audio string `json:"audio,omitempty"`
}

func registerVoice(a huma.API, d *Deps) {
	tag := "Voice"
	svc := func() (*voice.Service, error) {
		if s := d.Voice.Get(); s != nil {
			return s, nil
		}
		return nil, fail(errNoVoice)
	}
	huma.Register(a, op("get-voice-status", http.MethodGet, "/voice/status",
		"Text to speech and speech to text: their health, the providers this build has, and the system lines", tag),
		func(ctx context.Context, _ *struct{}) (*body[VoiceStatus], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			var out VoiceStatus
			st := s.Status()
			out.TTS, out.STT = st.TTS, st.STT
			out.Providers.TTS, out.Providers.STT = voice.Providers()
			if out.Providers.TTS == nil {
				out.Providers.TTS = []string{}
			}
			if out.Providers.STT == nil {
				out.Providers.STT = []string{}
			}
			out.SystemLines = []SystemLine{}
			for _, name := range []string{voice.LineSTTDown, voice.LineTTSDown} {
				text := s.Settings().SystemLine(name)
				sl := SystemLine{Name: name, Text: text}
				if l, ok, err := d.Lines.Named(ctx, s.Settings().TTS.Voice, name, text); err == nil && ok {
					sl.Line, sl.Audio = l.ID, l.AudioID
				}
				out.SystemLines = append(out.SystemLines, sl)
			}
			return &body[VoiceStatus]{out}, nil
		})

	type listIn struct {
		Voice    string `query:"voice" doc:"Only this voice"`
		Category string `query:"category" doc:"Only this category; - for the lines with none"`
		Q        string `query:"q" doc:"Text contains, case ignored"`
		Limit    int    `query:"limit" minimum:"0" maximum:"1000"`
	}
	huma.Register(a, op("list-voice-lines", http.MethodGet, "/voice/lines", "Stored voice lines, newest first", tag),
		func(ctx context.Context, in *listIn) (*body[list[voice.Line]], error) {
			if d.Lines == nil {
				return nil, fail(errNoVoice)
			}
			ls, err := d.Lines.List(ctx, voice.LineQuery{Voice: in.Voice, Category: in.Category, Text: in.Q, Limit: in.Limit})
			if err != nil {
				return nil, fail(err)
			}
			return &body[list[voice.Line]]{list[voice.Line]{Items: ls}}, nil
		})

	type lineIn struct {
		ID string `path:"id"`
	}
	type patchIn struct {
		ID   string `path:"id"`
		Body struct {
			Category string `json:"category" maxLength:"64" doc:"Empty removes it"`
		}
	}
	huma.Register(a, op("update-voice-line", http.MethodPatch, "/voice/lines/{id}", "Set a voice line's category", tag),
		func(ctx context.Context, in *patchIn) (*body[voice.Line], error) {
			if d.Lines == nil {
				return nil, fail(errNoVoice)
			}
			if err := d.Lines.SetCategory(ctx, in.ID, in.Body.Category); err != nil {
				return nil, fail(lineErr(err))
			}
			l, err := d.Lines.Get(ctx, in.ID)
			return &body[voice.Line]{l}, fail(lineErr(err))
		})
	huma.Register(a, op("delete-voice-line", http.MethodDelete, "/voice/lines/{id}",
		"Delete a take: the next time the line is said, it is made again", tag),
		func(ctx context.Context, in *lineIn) (*struct{}, error) {
			if d.Lines == nil {
				return nil, fail(errNoVoice)
			}
			return nil, fail(lineErr(d.Lines.Delete(ctx, in.ID)))
		})

	type speakIn struct {
		Body struct {
			Text string `json:"text" minLength:"1" maxLength:"2000"`
		}
	}
	type speakOut struct {
		Audio      string `json:"audio"`
		Line       string `json:"line"`
		Cached     bool   `json:"cached"`
		DurationMS int64  `json:"duration_ms"`
	}
	huma.Register(a, op("speak", http.MethodPost, "/voice/speak",
		"Speak a line in the current voice: a stored take when there is one, else made and stored", tag),
		func(ctx context.Context, in *speakIn) (*body[speakOut], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			sp, err := s.Speak(ctx, voice.Target{Operator: "console", Source: "console", Sink: trace.Discard}, in.Body.Text)
			if err != nil {
				return nil, fail(speakErr(err))
			}
			return &body[speakOut]{speakOut{Audio: sp.AudioID, Line: sp.LineID, Cached: sp.Cached,
				DurationMS: sp.Line.Audio.Duration().Milliseconds()}}, nil
		})
	type recordOut struct {
		Recorded int `json:"recorded"`
	}
	huma.Register(a, op("record-system-lines", http.MethodPost, "/voice/system-lines",
		"Record the system lines missing in the current voice", tag),
		func(ctx context.Context, _ *struct{}) (*body[recordOut], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			n, err := s.RecordSystem(ctx, voice.Target{Operator: "console", Source: "console", Sink: trace.Discard})
			if err != nil {
				return nil, fail(speakErr(err))
			}
			return &body[recordOut]{recordOut{Recorded: n}}, nil
		})

	type generateIn struct {
		Body struct {
			Category string `json:"category" minLength:"1" maxLength:"64" doc:"One of the categories GET /voice/categories lists"`
			Count    int    `json:"count" minimum:"1" maximum:"50"`
			// Operator picks whose persona the lines are written for; empty is the first operator's.
			Operator string `json:"operator,omitempty" maxLength:"64"`
		}
	}
	huma.Register(a, op("generate-voice-lines", http.MethodPost, "/voice/lines/generate",
		"Have a model write new stock lines of a category in the persona's voice, then speak and store each one (takes a minute or so)", tag),
		func(ctx context.Context, in *generateIn) (*body[voice.GenerateResult], error) {
			s, err := svc()
			if err != nil {
				return nil, err
			}
			sd, err := setup.Load(ctx, d.DB)
			if err != nil {
				return nil, fail(err)
			}
			opID := in.Body.Operator
			if opID == "" && len(sd.Operators) > 0 {
				opID = sd.Operators[0].ID
			}
			_, p, _, err := sd.For(opID)
			if err != nil {
				return nil, fail(apperr.New(apperr.CodeInvalid, "operator %q: %v", opID, err))
			}
			if _, ok := voice.CategoryAbout(in.Body.Category); !ok {
				return nil, fail(apperr.New(apperr.CodeInvalid, "no category %q", in.Body.Category))
			}
			w := d.LineWriter
			if w == nil {
				w = voice.ClaudeWriter(voice.DefaultWriterModel, 1, nil)
			}
			res, err := s.Generate(ctx, voice.GenerateRequest{Category: in.Body.Category, Count: in.Body.Count, Speaker: speakerOf(p),
				Target: voice.Target{Operator: "console", Source: "console", Sink: trace.Discard}}, w)
			if err != nil {
				return nil, fail(speakErr(err))
			}
			return &body[voice.GenerateResult]{res}, nil
		})
	type categoriesOut struct {
		Categories []voice.Category `json:"categories"`
	}
	huma.Register(a, op("list-voice-categories", http.MethodGet, "/voice/categories",
		"The stock-line categories lines can be written for", tag),
		func(context.Context, *struct{}) (*body[categoriesOut], error) {
			return &body[categoriesOut]{categoriesOut{voice.Categories}}, nil
		})

	huma.Register(a, op("get-health", http.MethodGet, "/health",
		"The server's health checks: each check's status, since when, its last error, and the recent changes", "System"),
		func(ctx context.Context, in *struct {
			Refresh bool `query:"refresh" doc:"Run the checks now"`
		}) (*body[obs.HealthView], error) {
			if d.Health == nil {
				return nil, fail(apperr.New(apperr.CodeUnavailable, "health checks are not running"))
			}
			if in.Refresh {
				return &body[obs.HealthView]{d.Health.Refresh(ctx)}, nil
			}
			return &body[obs.HealthView]{d.Health.View()}, nil
		})
}

func lineErr(err error) error {
	if errors.Is(err, voice.ErrNotFound) {
		return apperr.Wrap(apperr.CodeNotFound, err, "no such voice line")
	}
	return err
}

func speakErr(err error) error {
	switch {
	case errors.Is(err, voice.ErrOff):
		return apperr.Wrap(apperr.CodeUnavailable, err, "text to speech is off: set it up in the voice settings")
	case errors.Is(err, voice.ErrDown):
		return apperr.Wrap(apperr.CodeUnavailable, err, "%s", err.Error())
	case errors.Is(err, voice.ErrNothingToSay):
		return apperr.Wrap(apperr.CodeInvalid, err, "there is nothing to say in that text")
	}
	return apperr.Wrap(apperr.CodeUnavailable, err, "%s", err.Error())
}

// audio serves stored audio by id (GET /audio/{id}), with range requests
// so players can seek.
func (d *Deps) audio(w http.ResponseWriter, r *http.Request) {
	if d.Audio == nil {
		writeProblem(w, r, errNoVoice)
		return
	}
	a, obj, err := d.Audio.Open(r.Context(), r.PathValue("id"))
	if errors.Is(err, audiostore.ErrNotFound) {
		writeProblem(w, r, apperr.New(apperr.CodeNotFound, "no such audio"))
		return
	}
	if err != nil {
		writeProblem(w, r, err)
		return
	}
	defer func() { _ = obj.Close() }()
	w.Header().Set("Content-Type", a.ContentType())
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable") // content-addressed: never changes
	w.Header().Set("ETag", `"`+a.SHA256+`"`)
	w.Header().Set("X-Audio-Duration-Ms", strconv.FormatInt(a.DurationMS, 10))
	http.ServeContent(w, r, a.ID+"."+a.Format, a.CreatedAt.Truncate(time.Second), obj)
}

// speakerOf is a persona as the line writer sees it.
func speakerOf(p persona.Persona) voice.Speaker {
	sp := voice.Speaker{Name: p.Name, Summary: p.Summary, Samples: p.Lines.Good}
	for _, t := range p.Traits {
		sp.Traits = append(sp.Traits, fmt.Sprintf("%s (%s): %s", t.Name, t.Level, t.Practice))
	}
	return sp
}
