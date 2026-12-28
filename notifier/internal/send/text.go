package send

import (
	"fmt"
	"strings"
	"time"
)

var statusText = map[string]string{
	"FAILED":    "test failed",
	"TIMED_OUT": "timed out",
	"ERROR":     "did not run",
	"LOST":      "agent was lost",
}

func (s *Sender) text(m Message) string {
	var b strings.Builder
	switch m.Kind {
	case Test:
		return "This is a test message from CanaryGuard. The channel works."
	case Recovery:
		fmt.Fprintf(&b, "%s works again\n", m.Scenario)
		if d := m.FinishedAt.Sub(m.Since); !m.Since.IsZero() && d > 0 {
			fmt.Fprintf(&b, "It was down for %s\n", human(d))
		}
	default:
		fmt.Fprintf(&b, "%s: %s\n", m.Scenario, statusText[m.Status])
		if m.Reason != "" {
			fmt.Fprintf(&b, "%s\n", m.Reason)
		}
		if m.InARow > 1 {
			fmt.Fprintf(&b, "%d failures in a row since %s UTC\n", m.InARow, m.Since.UTC().Format("Jan 2 15:04"))
		}
	}
	b.WriteString(s.runURL(m))
	return b.String()
}

func (s *Sender) runURL(m Message) string { return s.publicURL + "/runs/" + m.RunID }

func human(d time.Duration) string {
	switch d = d.Round(time.Second); {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
	}
}

type payload struct {
	ID          string       `json:"id"`
	Event       string       `json:"event"` // failure, recovery, test
	CreatedAt   time.Time    `json:"created_at"`
	ProjectID   string       `json:"project_id"`
	Scenario    *scenarioRef `json:"scenario,omitempty"`
	Run         *runRef      `json:"run,omitempty"`
	InARow      int          `json:"failures_in_a_row,omitempty"`
	FailedSince *time.Time   `json:"failing_since,omitempty"`
	Text        string       `json:"text"`
}

type scenarioRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type runRef struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt time.Time  `json:"finished_at"`
	URL        string     `json:"url"`
}

// payload это тело webhook. Менять можно, только добавляя поля.
func (s *Sender) payload(m Message) payload {
	p := payload{
		ID: m.ID, Event: strings.ToLower(string(m.Kind)), CreatedAt: m.CreatedAt.UTC(), ProjectID: m.ProjectID, InARow: m.InARow, Text: s.text(m),
	}
	if m.Kind == Test {
		return p
	}
	p.Scenario = &scenarioRef{m.ScenarioID, m.Scenario}
	p.Run = &runRef{ID: m.RunID, Status: m.Status, Reason: m.Reason, FinishedAt: m.FinishedAt.UTC(), URL: s.runURL(m)}
	if !m.StartedAt.IsZero() {
		p.Run.StartedAt = new(m.StartedAt.UTC())
	}
	if !m.Since.IsZero() {
		p.FailedSince = new(m.Since.UTC())
	}
	return p
}
