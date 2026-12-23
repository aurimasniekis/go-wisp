package telegram

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-wisp/internal/attachment"
	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// A delivery says that nothing was sent only when the first of its sends is
// refused: once something went out, it may have arrived.
func TestDeliverFailsFromNthSend(t *testing.T) {
	long := strings.Repeat("a", maxTextUnits) + " and more"
	refused := &td.Error{Code: 400, Message: "Chat not found"}
	logout := &td.Error{Code: 401, Message: "Unauthorized"}
	for _, c := range []struct {
		name    string
		text    string
		files   int
		from    int
		err     error
		notSent bool
	}{
		{name: "the only text", text: "Hi.", from: 1, err: refused, notSent: true},
		{name: "logged out under the send", text: "Hi.", from: 1, err: logout},
		{name: "the first part", text: long, from: 1, err: refused, notSent: true},
		{name: "a later part", text: long, from: 2, err: refused},
		{name: "the only file", files: 1, from: 1, err: refused, notSent: true},
		{name: "the text before two files", text: "Both.", files: 2, from: 1, err: refused, notSent: true},
		{name: "a file after the text", text: "Both.", files: 2, from: 2, err: refused},
		{name: "both files", files: 2, from: 1, err: refused, notSent: true},
		{name: "the second file", files: 2, from: 2, err: refused},
		{name: "the file after a long text", text: long, files: 1, from: 3, err: refused},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGateway(t, nil)
			store := attachment.New(t.TempDir())
			f.g.cfg.Attachments = store
			var files []attachment.Attachment
			for range c.files {
				a, err := store.Upload(attachment.Attachment{Operator: "me", Name: "report.pdf", Source: "worker"}, strings.NewReader("%PDF-1.7"))
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, a)
			}
			f.client.mu.Lock()
			f.client.failFrom, f.client.failWith = c.from, c.err
			f.client.mu.Unlock()
			err := f.g.Deliver(t.Context(), f.a.Operators()[0], front.Delivery{Kind: front.KindSend, Target: SourceChat, Text: c.text, Files: files}, "t1")
			if err == nil {
				t.Fatal("delivered")
			}
			if got := NotSent(err); got != c.notSent {
				t.Errorf("NotSent(%v) = %v", err, got)
			}
		})
	}
}
