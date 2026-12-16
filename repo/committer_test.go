package repo

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// The Committer holds the architecture's core guarantee — all mutations
// of a unit of work land in ONE transaction or none do — so that
// guarantee is asserted directly against the driver's operation log.

func TestApply_CommitsAllMutationsInOneTransaction(t *testing.T) {
	conn := &stubConn{}
	committer := NewCommitter(newStubDB(t, conn))

	var order []string
	mutation := func(tag string) contracts.Mutation {
		return func(ctx context.Context, ex contracts.Executor) error {
			order = append(order, tag)
			_, err := ex.ExecContext(ctx, "Q-"+tag)
			return err
		}
	}

	if err := committer.Apply(context.Background(), mutation("status"), mutation("outbox")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"begin", "exec", "exec", "commit"}; !reflect.DeepEqual(conn.log, want) {
		t.Fatalf("want ops %v, got %v", want, conn.log)
	}
	if want := []string{"status", "outbox"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("mutations must run in order, got %v", order)
	}
}

func TestApply_RollsBackWhenAMutationFails(t *testing.T) {
	conn := &stubConn{}
	committer := NewCommitter(newStubDB(t, conn))

	boom := errors.New("optimistic lock lost")
	secondRan := false
	err := committer.Apply(context.Background(),
		func(ctx context.Context, ex contracts.Executor) error {
			_, _ = ex.ExecContext(ctx, "Q1")
			return boom
		},
		func(context.Context, contracts.Executor) error {
			secondRan = true
			return nil
		},
	)

	if !errors.Is(err, boom) {
		t.Fatalf("want mutation error surfaced, got %v", err)
	}
	if secondRan {
		t.Fatal("mutations after a failure must not run")
	}
	if want := []string{"begin", "exec", "rollback"}; !reflect.DeepEqual(conn.log, want) {
		t.Fatalf("want ops %v, got %v", want, conn.log)
	}
}

func TestApply_RollsBackWhenAMutationPanics(t *testing.T) {
	conn := &stubConn{}
	committer := NewCommitter(newStubDB(t, conn))

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the panic must propagate")
			}
		}()
		_ = committer.Apply(context.Background(), func(context.Context, contracts.Executor) error {
			panic("mutation bug")
		})
	}()

	// Even on panic the transaction must not stay open (it would pin a
	// pool connection and hold row locks until the conn is torn down).
	if want := []string{"begin", "rollback"}; !reflect.DeepEqual(conn.log, want) {
		t.Fatalf("want ops %v, got %v", want, conn.log)
	}
}

func TestApply_NoMutationsOpensNoTransaction(t *testing.T) {
	conn := &stubConn{}
	committer := NewCommitter(newStubDB(t, conn))

	if err := committer.Apply(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(conn.log) != 0 {
		t.Fatalf("no transaction expected, got ops %v", conn.log)
	}
}
