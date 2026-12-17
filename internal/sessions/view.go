package sessions

import (
	"context"
	"sort"
	"time"

	"github.com/kevindurb/focus-timer/internal/store"
)

// View is the client-facing representation of a session.
type View struct {
	ID        int64  `json:"id"`
	TaskID    string `json:"task_id"`
	TaskTitle string `json:"task_title"`
	Note      string `json:"note"`
	StartedAt int64  `json:"started_at"`
	PlannedS  int64  `json:"planned_s"`
	EndsAt    int64  `json:"ends_at"`
	EndedAt   *int64 `json:"ended_at,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	ActualS   int64  `json:"actual_s,omitempty"`
	Active    bool   `json:"active"`
}

// NewView converts a stored session into its JSON representation.
func NewView(s store.Session) View {
	return View{
		ID:        s.ID,
		TaskID:    s.TaskID,
		TaskTitle: s.TaskTitle,
		Note:      s.Note,
		StartedAt: s.StartedAt,
		PlannedS:  s.PlannedS,
		EndsAt:    s.EndsAt(),
		EndedAt:   s.EndedAt,
		Outcome:   s.Outcome,
		ActualS:   s.ActualS(),
		Active:    s.Active(),
	}
}

// Event is one SSE payload.
type Event struct {
	Type      string `json:"type"`
	ServerNow int64  `json:"server_now"`
	Session   *View  `json:"session,omitempty"`
}

// State is the /api/state and SSE snapshot payload.
type State struct {
	ServerNow int64 `json:"server_now"`
	Session   *View `json:"session"`
}

// State builds the current state for one account.
func (s *Service) State(sess *store.Session) State {
	state := State{ServerNow: s.now().Unix()}
	if sess != nil {
		view := NewView(*sess)
		state.Session = &view
	}
	return state
}

// DailyTotal is completed focus time for one local calendar day.
type DailyTotal struct {
	Day     string `json:"day"`
	Seconds int64  `json:"seconds"`
}

// History is the history payload.
type History struct {
	Sessions    []View       `json:"sessions"`
	DailyTotals []DailyTotal `json:"daily_totals"`
}

// History returns the owner's sessions newest first and completed seconds per
// local day.
func (s *Service) History(ctx context.Context, userID int64, limit int) (History, error) {
	rows, err := s.st.ListSessions(ctx, userID, limit)
	if err != nil {
		return History{}, err
	}
	h := History{Sessions: make([]View, 0, len(rows))}
	totals := map[string]int64{}
	var days []string
	for _, row := range rows {
		h.Sessions = append(h.Sessions, NewView(row))
		if row.Outcome != "completed" {
			continue
		}
		day := time.Unix(row.StartedAt, 0).In(s.cfg.Location).Format("2006-01-02")
		if _, ok := totals[day]; !ok {
			days = append(days, day)
		}
		totals[day] += row.ActualS()
	}
	sort.Sort(sort.Reverse(sort.StringSlice(days)))
	for _, day := range days {
		h.DailyTotals = append(h.DailyTotals, DailyTotal{Day: day, Seconds: totals[day]})
	}
	return h, nil
}
