package auditlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"

	"github.com/aurimasniekis/go-wisp/internal/store"
)

// CheckArchive walks the kept old log and sets b.ArchiveProblem when it is
// missing or is not what was converted, or b.ArchiveUnchecked when it can't
// be read. b is what BeforeUpgrade returned;
// without the conversion's event there is nothing to compare with. Like the
// check of the chain it reads the log page by page, in one transaction.
func (l *Log) CheckArchive(ctx context.Context, b *BeforeUpgrade) error {
	if b == nil || !b.recorded {
		return nil
	}
	var problem string
	err := l.db.ReadTx(ctx, "auditlog.archive", func(tx *store.Tx) (err error) {
		problem, err = checkArchive(ctx, tx, b)
		return err
	})
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		b.ArchiveUnchecked = err.Error()
		return nil
	}
	b.ArchiveProblem = problem
	return nil
}

func checkArchive(ctx context.Context, q audit.Querier, b *BeforeUpgrade) (string, error) {
	have, err := tables(ctx, q)
	if err != nil {
		return "", err
	}
	for _, t := range []string{archiveEvents, archivePrune} {
		if !have[t] {
			return "the table " + t + " is missing", nil
		}
	}
	// The same check as at the conversion: what it finds now and did not
	// find then is a change.
	res, err := verifyOld(ctx, q, archivedOld)
	if err != nil {
		return "", err
	}
	if !res.OK && !strings.Contains(b.Problem, chainProblem(res)) {
		return chainProblem(res), nil
	}
	// That check stops at the first damaged event, so the whole log is read
	// once more.
	var (
		events, headSeq int64
		headHash        []byte
		after           *int64
		digest          = sha256.New()
	)
	for {
		rows, err := oldRows(ctx, q, archivedOld, after)
		if err != nil {
			return "", err
		}
		for i := range rows {
			events++
			headSeq, headHash = rows[i].seq, rows[i].hash
			rows[i].addTo(digest)
		}
		if len(rows) < oldPage {
			break
		}
		after = &rows[len(rows)-1].seq
	}
	if err := addPrune(ctx, q, archivedOld, digest); err != nil {
		return "", err
	}
	switch {
	case headSeq != b.HeadSeq || !bytes.Equal(headHash, b.HeadHash):
		return "its last event is not the one that was converted", nil
	case b.digest != "" && b.digest != hex.EncodeToString(digest.Sum(nil)):
		return fmt.Sprintf("its %d events or its prune table are not the ones that were converted", events), nil
	}
	return "", nil
}

// chainProblem says what a failed check of the old chain found.
func chainProblem(res auditchain.Result) string {
	if res.BrokenAt == 0 {
		return res.Problem
	}
	return fmt.Sprintf("event %d: %s", res.BrokenAt, res.Problem)
}
