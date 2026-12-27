package load

import (
	"fmt"
	"strings"
	"time"
)

const (
	ingestGoal  = 100.0 // мс, p95
	controlGoal = 200.0
	// rateGoal: небольшой недобор это округление на границах прогона.
	rateGoal = 0.98
)

type goal struct {
	name, want, got string
	ok              bool
}

func (r Report) goals() []goal {
	return []goal{
		{"Events accepted", fmt.Sprintf("%.0f/s", r.Config.Rate), fmt.Sprintf("%.0f/s", r.Rate()), r.Rate() >= r.Config.Rate*rateGoal},
		{"Ingest p95", fmt.Sprintf("%.0f ms", ingestGoal), fmt.Sprintf("%.1f ms", r.Ingest.P95), r.Ingest.Count > 0 && r.Ingest.P95 <= ingestGoal},
		{"Control p95 under load", fmt.Sprintf("%.0f ms", controlGoal), fmt.Sprintf("%.1f ms", r.Control.P95), r.Control.Count > 0 && r.Control.P95 <= controlGoal},
		{"Control errors", "0", fmt.Sprint(r.Refused), r.Refused == 0},
		{"Lost events", "0", fmt.Sprint(r.Stored.Missing), r.Stored.Missing == 0},
		{"Repeated or foreign events", "0", fmt.Sprint(r.Stored.Extra), r.Stored.Extra == 0},
		{"Events out of order", "0", fmt.Sprint(r.Stored.Swapped), r.Stored.Swapped == 0},
	}
}

func (r Report) OK() bool {
	for _, g := range r.goals() {
		if !g.ok {
			return false
		}
	}
	return true
}

func (r Report) Markdown() string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("# Load test")
	p("")
	p("%s, %s. %d canaries, target %.0f events per second for %v, seed %d.", r.Began.UTC().Format("2006-01-02 15:04 UTC"), r.Config.URL,
		len(r.Config.Canaries), r.Config.Rate, r.Config.Duration, r.Config.Seed)
	if r.Config.Note != "" {
		p("")
		p("%s", r.Config.Note)
	}
	p("")
	p("| Goal | Want | Got | |")
	p("|---|---|---|---|")
	for _, g := range r.goals() {
		mark := "ok"
		if !g.ok {
			mark = "**missed**"
		}
		p("| %s | %s | %s | %s |", g.name, g.want, g.got, mark)
	}
	p("")
	p("%d events accepted in %v. Reading them all back from history and comparing took %v.", r.Accepted, r.Took.Round(time.Second), r.CaughtUp.Round(time.Second))
	p("Answers 429 and 503: %d, other failed attempts: %d. Both were repeated.", r.Busy, r.Errors)
	p("")
	p("| Latency, ms | Requests | p50 | p95 | p99 | max |")
	p("|---|---|---|---|---|---|")
	for _, row := range []struct {
		name string
		l    Latency
	}{{"Ingest", r.Ingest}, {"ListProjects, no load", r.Baseline}, {"ListProjects, under load", r.Control}} {
		p("| %s | %d | %.1f | %.1f | %.1f | %.1f |", row.name, row.l.Count, row.l.P50, row.l.P95, row.l.P99, row.l.Most)
	}
	p("")
	p("| Minute | Ingest p50 | Ingest p95 | Ingest p99 | Control p95 |")
	p("|---|---|---|---|---|")
	for i, m := range r.PerMinute {
		p("| %d | %.1f | %.1f | %.1f | %.1f |", i+1, m.Ingest.P50, m.Ingest.P95, m.Ingest.P99, m.Control.P95)
	}
	return b.String()
}
