package store_test

// The in-memory store is the test backend and the pre-database wiring, and its transaction model
// is snapshot-then-publish: WithTx copies the committed maps, runs the callback, and replaces the
// live maps with its copy. A direct seed write (AddUser, EnsureRoot) that lands between the
// snapshot and the publish is therefore erased at commit.
//
// This is a test-infrastructure race rather than a product one (the PostgreSQL store is the
// production backend), but it produced one real CI failure and makes tests randomly flaky, which
// is its own correctness problem. The seed writers now take the same transaction lock.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/EdisonJwa/newCloud/internal/store"
)

func TestAddUserDuringATransactionIsNotLost(t *testing.T) {
	m := store.NewMemory()

	started := make(chan struct{})
	release := make(chan struct{})
	txDone := make(chan struct{})
	go func() {
		_ = m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
			close(started)
			<-release
			return nil
		})
		close(txDone)
	}()
	<-started

	added := make(chan store.User, 1)
	go func() {
		added <- m.AddUser(store.User{Username: "seed-racer", Email: "seed-racer@example.test"})
	}()

	var (
		u      store.User
		seeded bool
	)
	select {
	case u = <-added:
		seeded = true
		// The write landed inside the transaction window. Without the seed lock, the commit
		// below replaces the user map with its older snapshot and the row disappears.
	case <-time.After(100 * time.Millisecond):
		// Blocked on the transaction lock: the behaviour this test is pinning.
	}
	close(release)
	<-txDone

	if !seeded {
		select {
		case u = <-added:
		case <-time.After(2 * time.Second):
			t.Fatal("AddUser never returned after the transaction finished")
		}
	}

	if err := m.WithTx(context.Background(), func(ctx context.Context, tx store.Tx) error {
		_, err := tx.UserByID(ctx, u.ID)
		if errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the user seeded during a transaction was lost at commit (id %s)", u.ID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
