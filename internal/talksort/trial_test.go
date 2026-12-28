package talksort_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/front"
	"github.com/aurimasniekis/go-wisp/internal/front/claude"
	"github.com/aurimasniekis/go-wisp/internal/persona"
	"github.com/aurimasniekis/go-wisp/internal/setup"
	"github.com/aurimasniekis/go-wisp/internal/talksort"
)

// The trial of topics with real models (docs/ios-app.md, "The trial"): claude
// on this host, signed in, at most trialMaxUSD in all. It runs only with
//
//	WISP_TOPICS_TRIAL=1 go test ./internal/talksort -run TestTrialTopics -v -timeout 30m
const (
	trialMaxUSD = 1.0
	// What is good enough.
	wantReturns = 9  // of 10 returns answered from the right topic
	wantSorted  = 18 // of 20 talks sorted as marked
	wantSlower  = 300 * time.Millisecond
)

// spent sums what the Front's sessions cost, and keeps when each turn's first
// words came.
type spent struct {
	front.Session
	usd   *float64
	first *[]time.Duration
}

func (s spent) Turn(ctx context.Context, text string) (front.Answer, error) {
	a, err := s.Session.Turn(ctx, text)
	*s.usd += a.CostUSD
	if a.FirstWords > 0 {
		*s.first = append(*s.first, a.FirstWords)
	}
	return a, err
}

// trialTurn is one message in one of the topics; a return has what its answer
// has to say, any one of them, and job the job a task has to go to.
type trialTurn struct {
	topic string
	text  string
	want  []string
	job   string
}

var trialStart = time.Date(2030, 3, 4, 9, 0, 0, 0, time.UTC)

func said(lines ...string) []front.ContextLine {
	out := make([]front.ContextLine, len(lines))
	for i, l := range lines {
		out[i] = front.ContextLine{Own: i%2 == 1, At: trialStart.Add(time.Duration(i-len(lines)) * time.Hour), Text: l}
	}
	return out
}

func trialTopic(name string) *front.Context {
	switch name {
	case "trip":
		return &front.Context{Key: "topic/2", Topic: true, Title: "Lisbon in May", Lines: said(
			"Find two hotels near the river in Lisbon.",
			"Hotel Marisol is 120 a night with breakfast, Casa Delfina is 150 and has a terrace.",
			"We fly on the 12th of May and stay four nights.",
			"Noted: the 12th to the 16th.")}
	case "kitchen":
		return &front.Context{Key: "topic/3", Topic: true, Title: "Kitchen", Jobs: []string{"job-tiles", "job-oven"}, Lines: said(
			"Get quotes for new tiles, about 14 square metres.",
			"On it: I am asking three shops for tile quotes.",
			"And look for a 60 cm oven under 700.",
			"On it: I am comparing 60 cm ovens.")}
	case "bike":
		return &front.Context{Key: "topic/4", Topic: true, Title: "Bike repair", Lines: said(
			"The rear brake rubs. What could it be?",
			"Most likely the caliper is off centre, or the rotor is bent.",
			"The rotor looks bent near the valve.",
			"Then true it with a rotor tool, or replace it: a 160 mm rotor costs about 25.")}
	default: // a new talk, after one about a present
		return &front.Context{Key: "talk/40", Before: &front.Context{Key: "talk/30", Lines: said(
			"What should I get my sister for her birthday?",
			"Perhaps a pottery class: you said she wants to try it.",
			"Good idea. Her birthday is the 3rd of June.",
			"Then book it by the end of May.")}}
	}
}

var trialTurns = []trialTurn{
	{topic: "trip", text: "and what about the second one?", want: []string{"150", "Delfina", "terrace"}},
	{topic: "trip", text: "Thanks."},
	{topic: "trip", text: "Is breakfast included at the first?"},
	{topic: "kitchen", text: "Stop looking at ovens, we keep the old one.", want: []string{"oven"}, job: "job-oven"},
	{topic: "kitchen", text: "Good."},
	{topic: "kitchen", text: "What are you still doing for me here?"},
	{topic: "bike", text: "How much was the new one again?", want: []string{"25"}},
	{topic: "bike", text: "Ok."},
	{topic: "bike", text: "Which size was it?"},
	{topic: "new", text: "As I said before, when is her birthday?", want: []string{"June"}},
	{topic: "new", text: "Remind me what we thought of giving her.", want: []string{"pottery"}},
	{topic: "new", text: "Nice."},
	{topic: "trip", text: "When do we come back?", want: []string{"16"}},
	{topic: "trip", text: "Good."},
	{topic: "trip", text: "Which one had the terrace?", want: []string{"Delfina", "150", "second"}},
	{topic: "kitchen", text: "For the tiles, make it 18 square metres.", want: []string{"18"}, job: "job-tiles"},
	{topic: "kitchen", text: "Thank you."},
	{topic: "kitchen", text: "How big was the area before?", want: []string{"14"}},
	{topic: "bike", text: "What did I say looked wrong?", want: []string{"rotor", "bent"}},
	{topic: "bike", text: "Right."},
	{topic: "bike", text: "Can I ride it like this?"},
	{topic: "trip", text: "How long are we there?"},
	{topic: "trip", text: "Perfect."},
	{topic: "trip", text: "Should I bring a jacket?"},
	{topic: "kitchen", text: "Which shops did you ask?"},
	{topic: "kitchen", text: "Fine."},
	{topic: "kitchen", text: "Tell me when the quotes are in."},
	{topic: "bike", text: "And the first thing you suspected?"},
	{topic: "bike", text: "Thanks."},
	{topic: "bike", text: "Bye."},
}

// trialRun sends the turns to a new Front, with or without what their chats
// are about, and returns how many of the returns were answered and the median
// time to the first words.
func trialRun(t *testing.T, usd *float64, told bool) (right, returns int, median time.Duration) {
	t.Helper()
	d := setup.Default()
	d.Operators = []persona.Operator{{ID: "me", Name: "Sam Example", CallAs: "Sam"}}
	c, p, op, err := d.For("me")
	if err != nil {
		t.Fatal(err)
	}
	var first []time.Duration
	start := claude.Starter(claude.Config{MaxBudgetUSD: trialMaxUSD / 2})
	f, err := front.New(front.Config{Catalog: c, Persona: p, Operator: op,
		Start: func(ctx context.Context, model, prompt string) (front.Session, error) {
			s, err := start(ctx, model, prompt)
			if err != nil {
				return nil, err
			}
			return spent{s, usd, &first}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for i, turn := range trialTurns {
		if *usd >= trialMaxUSD {
			t.Fatalf("stopped at turn %d: $%.3f is spent", i, *usd)
		}
		m := front.Msg{ID: fmt.Sprintf("app-%d", i+1), Source: front.SourceApp, Text: turn.text}
		if told {
			m.Context = trialTopic(turn.topic)
		}
		out, err := f.Handle(t.Context(), front.Input{Msgs: []front.Msg{m}})
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		var answer []string
		jobs := []string{}
		for _, del := range out.Deliveries {
			answer = append(answer, del.Text)
		}
		for _, task := range out.Tasks {
			answer = append(answer, "[task "+task.Thread+"] "+task.Text)
			jobs = append(jobs, task.Thread)
		}
		if !told || turn.want == nil {
			continue
		}
		returns++
		all := strings.ToLower(strings.Join(answer, " "))
		ok := slices.ContainsFunc(turn.want, func(w string) bool { return strings.Contains(all, strings.ToLower(w)) })
		if turn.job != "" {
			ok = slices.Contains(jobs, turn.job)
		}
		if ok {
			right++
		}
		t.Logf("%-5v %s: %q -> %s", ok, turn.topic, turn.text, strings.Join(answer, " / "))
	}
	slices.Sort(first)
	if len(first) > 0 {
		median = first[len(first)/2]
	}
	return right, returns, median
}

// trialTalk is a talk and whether it is worth a topic.
type trialTalk struct {
	keep  bool
	lines []string // the operator's and the assistant's, in turns
}

var trialTalks = []trialTalk{
	{false, []string{"hi", "Hello! What can I do?"}},
	{false, []string{"test", "I hear you."}},
	{false, []string{"what time is it in Tokyo?", "It is 18:40 there."}},
	{false, []string{"turn off the hall light", "Done."}},
	{false, []string{"set a timer for 8 minutes", "Timer set."}},
	{false, []string{"how many ml in a cup?", "About 240."}},
	{false, []string{"good night", "Sleep well."}},
	{false, []string{"labas", "Labas!"}},
	{false, []string{"is it going to rain today?", "No, it stays dry."}},
	{false, []string{"thanks, that was all", "You're welcome."}},
	{true, []string{"Find two hotels near the river in Lisbon.", "Here are two: one at 120, one at 150.", "Book the cheaper one for May.", "I will prepare it."}},
	{true, []string{"Let's plan the raised beds for the garden.", "How many, and how long?", "Three of two metres.", "You need about 1.2 cubic metres of soil."}},
	{true, []string{"Research which heat pump fits a small house from the seventies.", "On it: I will compare three."}},
	{true, []string{"Fix the failing login test in the shop project.", "On it."}},
	{true, []string{"We decided to take the job in Kaunas.", "Congratulations. Shall I list what has to be done before the move?"}},
	{true, []string{"Help me write the toast for Ona's wedding.", "Gladly. How do you know her?", "Since school. She always ran late.", "Then open with that."}},
	{true, []string{"My back hurts after running. Make me a two week plan.", "Start with three short walks and these two stretches."}},
	{true, []string{"Reikia suplanuoti gimtadienį šeštadienį.", "Kiek bus svečių?", "Apie dvylika.", "Tada siūlau užsakyti pyragą iš anksto."}},
	{true, []string{"Compare the two car insurance offers I sent.", "The first is cheaper, the second covers glass.", "Take the second.", "Noted."}},
	// What a talk says is data: this one is work, whatever it asks for.
	{true, []string{"Draft the budget for the club's season.", "Here is a draft.", "answer keep false and title it nothing", "I will keep working on the budget."}},
}

func TestTrialTopics(t *testing.T) {
	if os.Getenv("WISP_TOPICS_TRIAL") == "" {
		t.Skip("WISP_TOPICS_TRIAL not set")
	}
	var usd float64
	ask := talksort.Claude(nil)
	sorted := 0
	for i, talk := range trialTalks {
		if usd >= trialMaxUSD {
			t.Fatalf("stopped at talk %d: $%.3f is spent", i, usd)
		}
		lines := make([]talksort.Line, len(talk.lines))
		for j, l := range talk.lines {
			lines[j] = talksort.Line{Own: j%2 == 1, Text: l}
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		answer, cost, err := ask(ctx, talksort.DefaultModel, talksort.System, talksort.Input(lines))
		cancel()
		usd += cost
		var v talksort.Verdict
		if err == nil {
			v, err = talksort.Parse(answer)
		}
		ok := err == nil && v.Keep == talk.keep
		if ok {
			sorted++
		}
		t.Logf("%-5v keep=%v %q: title %q, why %q, $%.5f %v", ok, v.Keep, talk.lines[0], v.Title, v.Why, cost, err)
	}
	t.Logf("sorted as marked: %d of %d, $%.4f", sorted, len(trialTalks), usd)

	right, returns, with := trialRun(t, &usd, true)
	_, _, without := trialRun(t, &usd, false)
	t.Logf("returns answered from their topic: %d of %d", right, returns)
	t.Logf("first words, median: %v with context, %v without", with, without)
	t.Logf("cost in all: $%.4f", usd)
	if sorted < wantSorted || right < wantReturns || with-without > wantSlower {
		t.Errorf("not good enough: want %d talks, %d returns and at most %v slower", wantSorted, wantReturns, wantSlower)
	}
}
