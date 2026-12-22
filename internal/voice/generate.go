package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/speech"

	"github.com/aurimasniekis/go-wisp/internal/claudeauth"
)

// Category is a kind of stock line: said as it is, with no model, where a
// moment needs a voice at once.
type Category struct {
	Name string `json:"name"`
	// About says when the line is said, for the writer.
	About string `json:"about"`
}

// Categories are the stock-line categories lines can be written for.
var Categories = []Category{
	{CategoryGreeting, "Said the moment a call connects, before the operator has said anything: a short hello that invites them to talk."},
	{"filler", "Said while you look something up or think, so the line isn't silent: a few words that buy a moment."},
	{"ack", "A quick acknowledgement that you've got a request and are on it."},
	{"done", "Said when something you were doing is finished, before or without the details."},
	{"sorry", "Said when something went wrong or couldn't be done: short and calm, no grovelling."},
	{"goodbye", "Said as a call ends: a short, warm goodbye."},
}

// CategoryAbout returns a category's description; false when it is not one
// of Categories.
func CategoryAbout(name string) (string, bool) {
	for _, c := range Categories {
		if c.Name == name {
			return c.About, true
		}
	}
	return "", false
}

// Speaker is who the lines are written for: the persona, in a few lines.
type Speaker struct {
	Name    string
	Summary string
	// Traits are "name: how it shows".
	Traits []string
	// Samples are lines that sound like the persona.
	Samples []string
}

// Writer writes text for a prompt (a model, run once); it returns the text
// and what it cost.
type Writer func(ctx context.Context, prompt string) (string, float64, error)

// GenerateRequest asks for new stock lines.
type GenerateRequest struct {
	Category string
	// Count is how many lines to write, 1 to MaxGenerate.
	Count   int
	Speaker Speaker
	// Target records the lines spoken (items); its sink may discard them.
	Target Target
}

// MaxGenerate is the most lines one request writes.
const MaxGenerate = 50

// maxLineChars bounds a written line: stock lines are short.
const maxLineChars = 160

// Generated is one written line and what became of it.
type Generated struct {
	Text string `json:"text"`
	// Line and Audio are the stored take; empty when it was not made.
	Line  string `json:"line,omitempty"`
	Audio string `json:"audio,omitempty"`
	// Skipped says why a line was not made (already stored, too long, …);
	// Error that making it failed.
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
}

// GenerateResult is what a request made.
type GenerateResult struct {
	Lines []Generated `json:"lines"`
	// WriterCostUSD is what writing the lines cost (the speech is billed
	// by the provider, by character).
	WriterCostUSD float64 `json:"writer_cost_usd"`
}

// Generate has write write Count new lines of a category in the speaker's
// voice, then speaks and stores each one under the category in the current
// voice. Lines the voice already has (by key) are skipped.
func (s *Service) Generate(ctx context.Context, req GenerateRequest, write Writer) (GenerateResult, error) {
	about, ok := CategoryAbout(req.Category)
	if !ok {
		return GenerateResult{}, fmt.Errorf("voice: no category %q", req.Category)
	}
	if req.Count < 1 || req.Count > MaxGenerate {
		return GenerateResult{}, fmt.Errorf("voice: count %d is not between 1 and %d", req.Count, MaxGenerate)
	}
	if s.line == nil {
		return GenerateResult{}, ErrOff
	}
	voiceID := s.cfg.Settings.TTS.Voice
	have, err := s.cfg.Lines.List(ctx, LineQuery{Voice: voiceID, Category: req.Category, Limit: 200})
	if err != nil {
		return GenerateResult{}, err
	}
	var existing []string
	for _, l := range have {
		existing = append(existing, l.Text)
	}
	text, cost, err := write(ctx, generatePrompt(req, about, existing))
	if err != nil {
		return GenerateResult{}, fmt.Errorf("voice: write the lines: %w", err)
	}
	written, err := parseLines(text)
	if err != nil {
		return GenerateResult{WriterCostUSD: cost}, err
	}
	out := GenerateResult{WriterCostUSD: cost}
	// Which lines to make: in order, skipping what can't or needn't be,
	// until Count are picked.
	seen, picked := map[string]bool{}, 0
	for _, l := range written {
		if picked == req.Count {
			break
		}
		g := Generated{Text: l}
		key := Key(l)
		switch {
		case speech.Blank(speech.StripTags(l)):
			continue
		case utf8.RuneCountInString(l) > maxLineChars:
			g.Skipped = fmt.Sprintf("over %d characters", maxLineChars)
		case seen[key]:
			g.Skipped = "a repeat"
		}
		seen[key] = true
		if g.Skipped == "" {
			if _, found, err := s.cfg.Lines.Find(ctx, voiceID, key); err != nil {
				return out, err
			} else if found {
				g.Skipped = "already stored"
			}
		}
		if g.Skipped == "" {
			picked++
		}
		out.Lines = append(out.Lines, g)
	}
	// Made generateParallel at a time.
	var wg sync.WaitGroup
	sem := make(chan struct{}, generateParallel)
	for i := range out.Lines {
		if out.Lines[i].Skipped != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(g *Generated) {
			defer func() { <-sem; wg.Done() }()
			sp, err := s.speak(ctx, req.Target, g.Text, req.Category, "")
			if err != nil {
				g.Error = err.Error()
				return
			}
			g.Line, g.Audio = sp.LineID, sp.AudioID
		}(&out.Lines[i])
	}
	wg.Wait()
	return out, nil
}

// generateParallel is how many written lines are spoken at once.
const generateParallel = 3

func generatePrompt(req GenerateRequest, about string, existing []string) string {
	var b strings.Builder
	b.WriteString("You write short stock lines for a voice assistant. They are spoken by a text-to-speech voice, word for word, ")
	b.WriteString("whenever the moment comes, so they must fit any conversation.\n\n# Who speaks\n\n")
	sp := req.Speaker
	if sp.Name != "" {
		fmt.Fprintf(&b, "Name: %s\n", sp.Name)
	}
	if sp.Summary != "" {
		fmt.Fprintf(&b, "%s\n", sp.Summary)
	}
	if len(sp.Traits) > 0 {
		b.WriteString("\nCharacter:\n")
		for _, t := range sp.Traits {
			fmt.Fprintf(&b, "- %s\n", t)
		}
	}
	if len(sp.Samples) > 0 {
		b.WriteString("\nLines that sound like them (tone only):\n")
		for _, l := range sp.Samples {
			fmt.Fprintf(&b, "- %q\n", l)
		}
	}
	fmt.Fprintf(&b, "\n# The lines\n\nCategory: %s. %s\n\n", req.Category, about)
	fmt.Fprintf(&b, "Write %d different lines in this voice. Vary them: different words, lengths and moods, not one template.\n", req.Count+2)
	b.WriteString(`- Each line: 1 or 2 short spoken sentences, 2 to 14 words, contractions, plain words.
- Nothing that depends on the moment: no names, no times, no places, no topics, no promises of a result.
- No emoji, no markdown, no quotes around the line.
- Audio tags shape the delivery: a short direction in square brackets, right before the words it shapes, such as
  [laughs], [chuckles], [sighs], [excited], [warmly], [softly], [playfully], [curious], [cheerfully], [whispers],
  or a few words of your own ([trying not to laugh]). Use one in about half the lines, never more than one per line,
  and only where it fits the character.
`)
	if len(existing) > 0 {
		b.WriteString("\nThe voice already has these; write different ones:\n")
		for _, l := range existing {
			fmt.Fprintf(&b, "- %q\n", l)
		}
	}
	b.WriteString("\nAnswer with a JSON array of strings, the lines, and nothing else.")
	return b.String()
}

// parseLines reads the JSON array of strings in a writer's answer.
func parseLines(text string) ([]string, error) {
	i, j := strings.IndexByte(text, '['), strings.LastIndexByte(text, ']')
	if i < 0 || j < i {
		return nil, errors.New("voice: the writer's answer holds no JSON array")
	}
	// The array may itself start with an audio tag: find the [ that opens
	// a JSON array.
	for i < j {
		var out []string
		if err := json.Unmarshal([]byte(text[i:j+1]), &out); err == nil {
			for k := range out {
				out[k] = strings.TrimSpace(out[k])
			}
			return out, nil
		}
		next := strings.IndexByte(text[i+1:], '[')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return nil, errors.New("voice: the writer's answer is not a JSON array of strings")
}

// DefaultWriterModel writes stock lines.
const DefaultWriterModel = "claude-opus-5-5"

// ClaudeWriter writes with claude -p on this host, with no tools, no
// settings, no memory and at most maxUSD. auth returns the credential, read
// at each call; nil or a zero Auth leaves the CLI its own environment and
// login. extra are more options (tests: WithBinary).
func ClaudeWriter(model string, maxUSD float64, auth func() (settings.Auth, error), extra ...headless.Option) Writer {
	return func(ctx context.Context, prompt string) (string, float64, error) {
		var cred settings.Auth
		if auth != nil {
			var err error
			if cred, err = auth(); err != nil {
				return "", 0, fmt.Errorf("credential: %w", err)
			}
		}
		opts := []headless.Option{headless.WithModel(model),
			headless.WithTools(),
			headless.WithStrictMCPConfig(),
			headless.WithSettingSources(),
			headless.WithDisableSlashCommands(),
			headless.WithMaxBudgetUSD(maxUSD),
			headless.WithEnv("CLAUDE_CODE_DISABLE_AUTO_MEMORY", "1")}
		res, err := headless.New().Run(ctx, prompt, append(append(opts, claudeauth.Options(cred)...), extra...)...)
		cost := 0.0
		if res != nil {
			cost = res.TotalCostUSD
		}
		if err != nil {
			return "", cost, claudeauth.Explain(err, claudeauth.MissingHost)
		}
		return res.Result, cost, nil
	}
}
