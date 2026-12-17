package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func testKey() []byte { return bytes.Repeat([]byte{0x42}, 32) }

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "focus.db"), testKey())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func mustUser(t *testing.T, st *Store, subject string) User {
	t.Helper()
	u, err := st.UpsertUser(context.Background(), "https://id.example.com", subject, subject+"@example.com", 1000)
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	return u
}

func TestMigrationAppliesOnceAndSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "focus.db")
	ctx := context.Background()

	st, err := Open(path, testKey())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var version, appliedAt int
	if err := st.DB().QueryRowContext(ctx, `SELECT version, applied_at FROM schema_migrations`).Scan(&version, &appliedAt); err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if version != 1 {
		t.Fatalf("schema version = %d, want 1", version)
	}
	for _, table := range []string{"users", "todoist_accounts", "sessions", "push_subscriptions", "schema_migrations"} {
		var name string
		err := st.DB().QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Errorf("table %s missing: %v", table, err)
		}
	}
	var indexSQL string
	if err := st.DB().QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'one_active_session'`).Scan(&indexSQL); err != nil {
		t.Fatalf("active session index missing: %v", err)
	}
	if !bytes.Contains([]byte(indexSQL), []byte("WHERE ended_at IS NULL")) {
		t.Errorf("index is not partial: %s", indexSQL)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path, testKey())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	var version2, appliedAt2, count int
	if err := reopened.DB().QueryRowContext(ctx, `SELECT COUNT(*), MAX(version), MAX(applied_at) FROM schema_migrations`).
		Scan(&count, &version2, &appliedAt2); err != nil {
		t.Fatalf("read migration after reopen: %v", err)
	}
	if count != 1 || version2 != version || appliedAt2 != appliedAt {
		t.Fatalf("migration re-applied: count=%d version=%d appliedAt=%d (was %d)", count, version2, appliedAt2, appliedAt)
	}
}

func TestOpenAppliesPragmasAndPersistsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "focus.db")
	ctx := context.Background()

	st, err := Open(path, testKey())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	var journal string
	if err := st.DB().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if journal != "wal" {
		t.Errorf("journal_mode = %q, want wal", journal)
	}
	var fk, busy int
	if err := st.DB().QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
	if err := st.DB().QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}
	if busy != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", busy)
	}

	user := mustUser(t, st, "persist")
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path, testKey())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	got, err := reopened.UserByID(ctx, user.ID)
	if err != nil {
		t.Fatalf("UserByID after reopen: %v", err)
	}
	if got.Subject != "persist" || got.Email != "persist@example.com" {
		t.Fatalf("user after reopen = %+v", got)
	}
}

func TestUpsertUserUpdatesEmailWithoutNewAccount(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	first, err := st.UpsertUser(ctx, "https://id.example.com", "subject-1", "old@example.com", 1000)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	second, err := st.UpsertUser(ctx, "https://id.example.com", "subject-1", "new@example.com", 2000)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("email change created a new account: %d vs %d", first.ID, second.ID)
	}
	if second.Email != "new@example.com" {
		t.Errorf("email = %q", second.Email)
	}
	if second.CreatedAt != first.CreatedAt {
		t.Errorf("created_at changed: %d vs %d", second.CreatedAt, first.CreatedAt)
	}

	other, err := st.UpsertUser(ctx, "https://other.example.com", "subject-1", "x@example.com", 3000)
	if err != nil {
		t.Fatalf("other issuer upsert: %v", err)
	}
	if other.ID == first.ID {
		t.Fatal("different issuers collided on subject")
	}
}

func TestCreateSessionEnforcesOneActive(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	user := mustUser(t, st, "active")

	first, err := st.CreateSession(ctx, Session{UserID: user.ID, TaskTitle: "Write", StartedAt: 100, PlannedS: 1500})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !first.Active() || first.EndsAt() != 1600 {
		t.Fatalf("created session = %+v", first)
	}
	if _, err := st.CreateSession(ctx, Session{UserID: user.ID, TaskTitle: "Second", StartedAt: 200, PlannedS: 60}); !errors.Is(err, ErrActiveSession) {
		t.Fatalf("second active session error = %v, want ErrActiveSession", err)
	}

	active, err := st.ActiveSession(ctx, user.ID)
	if err != nil {
		t.Fatalf("ActiveSession: %v", err)
	}
	if active.ID != first.ID {
		t.Errorf("active session = %d, want %d", active.ID, first.ID)
	}

	if _, claimed, err := st.FinalizeSession(ctx, user.ID, first.ID, 1600, "completed"); err != nil || !claimed {
		t.Fatalf("finalize = claimed %v, err %v", claimed, err)
	}
	second, err := st.CreateSession(ctx, Session{UserID: user.ID, TaskTitle: "Now", StartedAt: 1700, PlannedS: 60})
	if err != nil {
		t.Fatalf("create after finalize: %v", err)
	}
	if second.TaskID != "" || second.WritebackState != "none" {
		t.Errorf("free session = %+v", second)
	}
}

func TestCrossUserQueriesAreIsolated(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	alice := mustUser(t, st, "alice")
	bob := mustUser(t, st, "bob")

	aliceSession, err := st.CreateSession(ctx, Session{UserID: alice.ID, TaskID: "t1", TaskTitle: "Alice task", StartedAt: 100, PlannedS: 600})
	if err != nil {
		t.Fatalf("alice session: %v", err)
	}
	if _, err := st.CreateSession(ctx, Session{UserID: bob.ID, TaskTitle: "Bob task", StartedAt: 200, PlannedS: 600}); err != nil {
		t.Fatalf("bob session: %v", err)
	}

	if _, err := st.SessionByID(ctx, bob.ID, aliceSession.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob reading alice session error = %v, want ErrNotFound", err)
	}
	bobSessions, err := st.ListSessions(ctx, bob.ID, 10)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(bobSessions) != 1 || bobSessions[0].TaskTitle != "Bob task" {
		t.Errorf("bob sessions = %+v", bobSessions)
	}
	if _, err := st.ExtendSession(ctx, bob.ID, aliceSession.ID, 60); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob extending alice session error = %v, want ErrNotFound", err)
	}

	if err := st.SaveTodoistToken(ctx, alice.ID, "alice-token", "data:read_write", 1000); err != nil {
		t.Fatalf("save alice token: %v", err)
	}
	if _, err := st.TodoistToken(ctx, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("bob token error = %v, want ErrNotFound", err)
	}

	sub, err := st.UpsertSubscription(ctx, Subscription{UserID: alice.ID, Endpoint: "https://push.example.com/a", P256DH: "k", Auth: "a", CreatedAt: 1000})
	if err != nil {
		t.Fatalf("alice subscription: %v", err)
	}
	if n, _ := st.CountSubscriptions(ctx, bob.ID); n != 0 {
		t.Errorf("bob subscription count = %d, want 0", n)
	}
	if err := st.DeleteSubscription(ctx, bob.ID, sub.Endpoint); err != nil {
		t.Fatalf("bob deleting alice subscription: %v", err)
	}
	if n, _ := st.CountSubscriptions(ctx, alice.ID); n != 1 {
		t.Errorf("bob deleted alice's subscription; count = %d", n)
	}
}

func TestTokenVaultRoundTripTamperAndPlaintextAtRest(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	user := mustUser(t, st, "vault")
	const token = "todoist_plaintext_token_123"

	if err := st.SaveTodoistToken(ctx, user.ID, token, "data:read_write", 5000); err != nil {
		t.Fatalf("SaveTodoistToken: %v", err)
	}
	got, err := st.TodoistToken(ctx, user.ID)
	if err != nil {
		t.Fatalf("TodoistToken: %v", err)
	}
	if got != token {
		t.Fatalf("token = %q, want round-trip", got)
	}
	conn, err := st.TodoistConnection(ctx, user.ID)
	if err != nil || !conn.Connected {
		t.Fatalf("connection = %+v, err %v", conn, err)
	}

	var raw []byte
	if err := st.DB().QueryRowContext(ctx, `SELECT token_enc FROM todoist_accounts WHERE user_id = ?`, user.ID).Scan(&raw); err != nil {
		t.Fatalf("raw dump: %v", err)
	}
	if bytes.Contains(raw, []byte(token)) {
		t.Fatal("plaintext token present in raw row dump")
	}
	if len(raw) < 1+12+16 || raw[0] != vaultVersion {
		t.Fatalf("stored blob not versioned with nonce: %x", raw)
	}

	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := st.DB().ExecContext(ctx, `UPDATE todoist_accounts SET token_enc = ? WHERE user_id = ?`, tampered, user.ID); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := st.TodoistToken(ctx, user.ID); !errors.Is(err, ErrTampered) {
		t.Fatalf("tampered token error = %v, want ErrTampered", err)
	}

	if err := st.MarkTodoistDisconnected(ctx, user.ID, 6000); err != nil {
		t.Fatalf("MarkTodoistDisconnected: %v", err)
	}
	if _, err := st.TodoistToken(ctx, user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disconnected token error = %v, want ErrNotFound", err)
	}
	conn, err = st.TodoistConnection(ctx, user.ID)
	if err != nil || conn.Connected || conn.DisconnectedAt == nil {
		t.Fatalf("disconnected connection = %+v, err %v", conn, err)
	}
}

func TestFinalizeOnceUnderConcurrency(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	user := mustUser(t, st, "race")
	sess, err := st.CreateSession(ctx, Session{UserID: user.ID, TaskID: "task-9", TaskTitle: "Race", StartedAt: 1000, PlannedS: 60})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	const finalizers = 2
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		claimed int
		errs    []error
	)
	start := make(chan struct{})
	for i := 0; i < finalizers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, didClaim, err := st.FinalizeSession(ctx, user.ID, sess.ID, 1060, "completed")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if didClaim {
				claimed++
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("finalizers errored: %v", errs)
	}
	if claimed != 1 {
		t.Fatalf("claimed transitions = %d, want exactly 1", claimed)
	}

	final, err := st.SessionByID(ctx, user.ID, sess.ID)
	if err != nil {
		t.Fatalf("SessionByID: %v", err)
	}
	if final.Active() || final.Outcome != "completed" {
		t.Fatalf("final session = %+v", final)
	}
	if final.WritebackState != "pending" || final.WritebackAttempts != 0 {
		t.Errorf("write-back state = %q attempts %d, want pending/0", final.WritebackState, final.WritebackAttempts)
	}
	if *final.EndedAt != 1060 || final.ActualS() != 60 {
		t.Errorf("ended_at = %d actual = %d", *final.EndedAt, final.ActualS())
	}
}
