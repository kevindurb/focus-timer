package sessions

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kevindurb/focus-timer/internal/store"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func testConfig() Config {
	return Config{
		DefaultDuration: 25 * time.Minute,
		MinDuration:     time.Minute,
		MaxDuration:     8 * time.Hour,
		Location:        time.UTC,
	}
}

func newTestService(t *testing.T, clock *fakeClock, opts ...Option) (*Service, *store.Store, store.User) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "sessions.db"), []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	user, err := st.UpsertUser(context.Background(), "https://id.example.com", "subject-1", "user@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	opts = append([]Option{WithClock(clock.Now)}, opts...)
	return New(st, testConfig(), opts...), st, user
}

func mustReceive(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for event")
	}
	return Event{}
}

func TestStartUsesDefaultsAndSnapshotsTask(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	svc, st, user := newTestService(t, clock)
	ch, cancel := svc.Hub().Subscribe(user.ID)
	defer cancel()

	sess, err := svc.Start(context.Background(), user.ID, StartRequest{
		TaskID:    "task-1",
		TaskTitle: "Write the report",
		Note:      "deep work",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if sess.PlannedS != 1500 {
		t.Errorf("planned = %d, want default 1500", sess.PlannedS)
	}
	if sess.TaskID != "task-1" || sess.TaskTitle != "Write the report" || sess.Note != "deep work" {
		t.Errorf("session = %+v", sess)
	}
	if sess.StartedAt != clock.Now().Unix() || !sess.Active() {
		t.Errorf("started = %d active = %v", sess.StartedAt, sess.Active())
	}
	ev := mustReceive(t, ch)
	if ev.Type != "session.started" || ev.Session == nil || ev.Session.ID != sess.ID {
		t.Fatalf("event = %+v", ev)
	}
	if ev.ServerNow != clock.Now().Unix() {
		t.Errorf("event server_now = %d", ev.ServerNow)
	}
	active, err := st.ActiveSession(context.Background(), user.ID)
	if err != nil || active.ID != sess.ID {
		t.Fatalf("active = %+v, err %v", active, err)
	}
}

func TestStartRejectsDurationOutsideBounds(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	svc, st, user := newTestService(t, clock)
	ctx := context.Background()

	for _, duration := range []int64{59, 8*3600 + 1, -5} {
		if _, err := svc.Start(ctx, user.ID, StartRequest{DurationS: duration}); !errors.Is(err, ErrInvalidDuration) {
			t.Errorf("duration %d error = %v, want ErrInvalidDuration", duration, err)
		}
	}
	if _, err := st.ActiveSession(ctx, user.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("rejected duration left state behind")
	}

	sess, err := svc.Start(ctx, user.ID, StartRequest{DurationS: 60})
	if err != nil || sess.PlannedS != 60 {
		t.Fatalf("minimum duration start = %+v, err %v", sess, err)
	}
}

func TestSecondStartConflictsAndReplacementAbandons(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	svc, st, user := newTestService(t, clock)
	ctx := context.Background()

	first, err := svc.Start(ctx, user.ID, StartRequest{TaskTitle: "First", DurationS: 600})
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	clock.Advance(30 * time.Second)

	if _, err := svc.Start(ctx, user.ID, StartRequest{TaskTitle: "Second", DurationS: 600}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict error = %v, want ErrConflict", err)
	}
	active, err := st.ActiveSession(ctx, user.ID)
	if err != nil || active.ID != first.ID {
		t.Fatalf("conflict changed active session: %+v, %v", active, err)
	}

	second, err := svc.Start(ctx, user.ID, StartRequest{TaskTitle: "Second", DurationS: 900, Replace: true})
	if err != nil {
		t.Fatalf("replacement start: %v", err)
	}
	previous, err := st.SessionByID(ctx, user.ID, first.ID)
	if err != nil {
		t.Fatalf("previous session: %v", err)
	}
	if previous.Active() || previous.Outcome != "abandoned" {
		t.Errorf("previous session = %+v, want abandoned", previous)
	}
	if previous.ActualS() != 30 {
		t.Errorf("previous actual = %d, want 30", previous.ActualS())
	}
	active, err = st.ActiveSession(ctx, user.ID)
	if err != nil || active.ID != second.ID {
		t.Fatalf("replacement not active: %+v, %v", active, err)
	}
}

func TestStartWithoutTaskIsAllowed(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	svc, _, user := newTestService(t, clock)
	sess, err := svc.Start(context.Background(), user.ID, StartRequest{TaskTitle: "Free writing", DurationS: 1200})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if sess.TaskID != "" || sess.WritebackState != "none" {
		t.Errorf("free session = %+v", sess)
	}
}

func TestExtendMovesEndAndRejectsFinished(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	svc, st, user := newTestService(t, clock)
	ctx := context.Background()
	sess, err := svc.Start(ctx, user.ID, StartRequest{TaskTitle: "Focus", DurationS: 600})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ch, cancel := svc.Hub().Subscribe(user.ID)
	defer cancel()

	extended, err := svc.Extend(ctx, user.ID, sess.ID, 300)
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if extended.PlannedS != 900 || extended.EndsAt() != sess.StartedAt+900 {
		t.Errorf("extended = %+v", extended)
	}
	ev := mustReceive(t, ch)
	if ev.Type != "session.extended" || ev.Session.PlannedS != 900 {
		t.Errorf("event = %+v", ev)
	}

	if _, err := svc.Extend(ctx, user.ID, sess.ID, 30); !errors.Is(err, ErrInvalidDuration) {
		t.Errorf("short extension error = %v, want ErrInvalidDuration", err)
	}
	if _, err := svc.Abandon(ctx, user.ID, sess.ID); err != nil {
		t.Fatalf("Abandon: %v", err)
	}
	if _, err := svc.Extend(ctx, user.ID, sess.ID, 300); !errors.Is(err, ErrEnded) {
		t.Errorf("extend finished error = %v, want ErrEnded", err)
	}

	other, err := st.UpsertUser(ctx, "https://id.example.com", "subject-2", "other@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Extend(ctx, other.ID, sess.ID, 300); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-user extend error = %v, want ErrNotFound", err)
	}
}

func TestAbandonRecordsElapsedAndSkipsCompletion(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	var completions atomic.Int32
	svc, st, user := newTestService(t, clock, WithCompletionHook(func(context.Context, store.Session) {
		completions.Add(1)
	}))
	ctx := context.Background()
	sess, err := svc.Start(ctx, user.ID, StartRequest{TaskID: "t", TaskTitle: "Task", DurationS: 600})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	clock.Advance(90 * time.Second)
	abandoned, err := svc.Abandon(ctx, user.ID, sess.ID)
	if err != nil {
		t.Fatalf("Abandon: %v", err)
	}
	if abandoned.Outcome != "abandoned" || abandoned.ActualS() != 90 {
		t.Errorf("abandoned = %+v", abandoned)
	}
	if abandoned.WritebackState != "none" {
		t.Errorf("abandoned write-back = %q, want none", abandoned.WritebackState)
	}
	if completions.Load() != 0 {
		t.Error("abandon triggered completion hook")
	}
	if _, err := svc.Abandon(ctx, user.ID, sess.ID); !errors.Is(err, ErrEnded) {
		t.Errorf("second abandon error = %v, want ErrEnded", err)
	}
	saved, err := st.SessionByID(ctx, user.ID, sess.ID)
	if err != nil || saved.Active() {
		t.Fatalf("saved = %+v, err %v", saved, err)
	}
}

func TestSweeperFinalizesOnceConcurrently(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	var completions atomic.Int32
	svc, st, user := newTestService(t, clock, WithCompletionHook(func(_ context.Context, s store.Session) {
		if s.Outcome != "completed" || s.TaskID != "task-7" {
			t.Errorf("completion hook got %+v", s)
		}
		completions.Add(1)
	}))
	ctx := context.Background()
	sess, err := svc.Start(ctx, user.ID, StartRequest{TaskID: "task-7", TaskTitle: "Sweep", DurationS: 60})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	clock.Advance(61 * time.Second)

	var wg sync.WaitGroup
	total := atomic.Int32{}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := svc.SweepOnce(ctx)
			if err != nil {
				t.Errorf("SweepOnce: %v", err)
			}
			total.Add(int32(n))
		}()
	}
	wg.Wait()
	if total.Load() != 1 || completions.Load() != 1 {
		t.Fatalf("transitions = %d, completions = %d; want 1 each", total.Load(), completions.Load())
	}
	saved, err := st.SessionByID(ctx, user.ID, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Outcome != "completed" || *saved.EndedAt != sess.EndsAt() {
		t.Errorf("saved = %+v, want completed at planned end", saved)
	}
	if saved.WritebackState != "pending" {
		t.Errorf("write-back = %q, want pending", saved.WritebackState)
	}
}

func TestSweeperRecoversAfterRestartAndLeavesFutureActive(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	_, st, user := newTestService(t, clock)
	ctx := context.Background()

	overdue, err := st.CreateSession(ctx, store.Session{
		UserID: user.ID, TaskID: "t-1", TaskTitle: "Before restart",
		StartedAt: clock.Now().Unix() - 120, PlannedS: 60,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	futureUser, err := st.UpsertUser(ctx, "https://id.example.com", "future-user", "future@example.com", clock.Now().Unix())
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	future, err := st.CreateSession(ctx, store.Session{
		UserID: futureUser.ID, TaskTitle: "Future", StartedAt: clock.Now().Unix(), PlannedS: 600,
	})
	if err != nil {
		t.Fatalf("CreateSession future: %v", err)
	}
	_ = overdue

	restarted := New(st, testConfig(), WithClock(clock.Now))
	n, err := restarted.SweepOnce(ctx)
	if err != nil {
		t.Fatalf("SweepOnce: %v", err)
	}
	if n != 1 {
		t.Fatalf("recovered %d sessions, want 1", n)
	}
	futureSaved, err := st.SessionByID(ctx, futureUser.ID, future.ID)
	if err != nil || !futureSaved.Active() {
		t.Fatalf("future session was finalized: %+v, %v", futureSaved, err)
	}
}

func TestHistoryTotalsByConfiguredZoneAndIsolation(t *testing.T) {
	clock := newFakeClock(time.Unix(1_700_000_000, 0))
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	svc, st, user := newTestService(t, clock)
	svc.cfg.Location = loc
	ctx := context.Background()

	mustCompleted := func(userID, startedAt, planned, actual int64, outcome string) store.Session {
		t.Helper()
		sess, err := st.CreateSession(ctx, store.Session{UserID: userID, TaskTitle: "x", StartedAt: startedAt, PlannedS: planned})
		if err != nil {
			t.Fatal(err)
		}
		sess, claimed, err := st.FinalizeSession(ctx, userID, sess.ID, startedAt+actual, outcome)
		if err != nil || !claimed {
			t.Fatalf("finalize: %v %v", err, claimed)
		}
		return sess
	}

	// 2026-01-01 22:00 EST and 2026-01-02 01:00 EST.
	jan1 := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC).Unix()
	jan2 := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC).Unix()
	mustCompleted(user.ID, jan1, 600, 600, "completed")
	mustCompleted(user.ID, jan2, 1200, 1200, "completed")
	mustCompleted(user.ID, jan2+3600, 300, 60, "abandoned")

	other, err := st.UpsertUser(ctx, "https://id.example.com", "other", "o@example.com", 1000)
	if err != nil {
		t.Fatal(err)
	}
	mustCompleted(other.ID, jan2, 999, 999, "completed")

	h, err := svc.History(ctx, user.ID, 10)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(h.Sessions) != 3 {
		t.Fatalf("sessions = %d, want 3", len(h.Sessions))
	}
	if h.Sessions[0].EndedAt == nil || *h.Sessions[0].EndedAt != jan2+3600+60 {
		t.Errorf("history not newest first: %+v", h.Sessions[0])
	}
	if len(h.DailyTotals) != 2 {
		t.Fatalf("daily totals = %+v", h.DailyTotals)
	}
	if h.DailyTotals[0].Day != "2026-01-02" || h.DailyTotals[0].Seconds != 1200 {
		t.Errorf("jan2 total = %+v", h.DailyTotals[0])
	}
	if h.DailyTotals[1].Day != "2026-01-01" || h.DailyTotals[1].Seconds != 600 {
		t.Errorf("jan1 total = %+v", h.DailyTotals[1])
	}
	for _, v := range h.Sessions {
		if v.TaskTitle == "x" && v.ID == 0 {
			t.Error("zero session")
		}
	}
}
