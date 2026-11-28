package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// testCommand 是 mailbox 测试用的最小 command 实现。
type testCommand struct {
	id string
	k  commandKind
	p  int
	n  int
}

func (c testCommand) commandID() string { return c.id }
func (c testCommand) kind() commandKind { return c.k }

func mkCmd(id string) testCommand { return testCommand{id: id, k: cmdSend} }

func TestMailboxDefaultCapacity(t *testing.T) {
	m := newMailbox(0)
	if got, want := m.size, defaultMailboxCapacity; got != want {
		t.Fatalf("default capacity = %d, want %d", got, want)
	}
	for i := 0; i < defaultMailboxCapacity; i++ {
		if err := m.enqueue(mkCmd(fmt.Sprintf("c%d", i))); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	if err := m.enqueue(mkCmd("overflow")); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("enqueue over capacity err = %v, want ErrMailboxFull", err)
	}
	if got, want := m.depth(), defaultMailboxCapacity; got != want {
		t.Fatalf("depth = %d, want %d", got, want)
	}

	m2 := newMailbox(-5)
	if got, want := m2.size, defaultMailboxCapacity; got != want {
		t.Fatalf("negative size capacity = %d, want %d", got, want)
	}
}

func TestMailboxFIFO(t *testing.T) {
	const count = 200
	m := newMailbox(0)
	for i := 0; i < count; i++ {
		if err := m.enqueue(mkCmd(fmt.Sprintf("c%d", i))); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	for i := 0; i < count; i++ {
		cmd, ok := m.receive(context.Background())
		if !ok {
			t.Fatalf("receive %d returned closed", i)
		}
		if got, want := cmd.commandID(), fmt.Sprintf("c%d", i); got != want {
			t.Fatalf("receive %d = %s, want %s", i, got, want)
		}
	}
	if got := m.depth(); got != 0 {
		t.Fatalf("depth after drain = %d, want 0", got)
	}
}

func TestMailboxBoundedRejection(t *testing.T) {
	m := newMailbox(2)
	if err := m.enqueue(mkCmd("a")); err != nil {
		t.Fatalf("enqueue a: %v", err)
	}
	if err := m.enqueue(mkCmd("b")); err != nil {
		t.Fatalf("enqueue b: %v", err)
	}
	if err := m.enqueue(mkCmd("c")); !errors.Is(err, ErrMailboxFull) {
		t.Fatalf("third enqueue err = %v, want ErrMailboxFull", err)
	}
	// 取走一条后应重新可入队。
	if _, ok := m.receive(context.Background()); !ok {
		t.Fatalf("receive failed")
	}
	if err := m.enqueue(mkCmd("c")); err != nil {
		t.Fatalf("enqueue after drain: %v", err)
	}
}

func TestMailboxCloseDrain(t *testing.T) {
	m := newMailbox(8)
	for _, id := range []string{"a", "b", "c"} {
		if err := m.enqueue(mkCmd(id)); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	m.close()
	m.close() // 幂等

	for _, want := range []string{"a", "b", "c"} {
		cmd, ok := m.receive(context.Background())
		if !ok {
			t.Fatalf("closed mailbox dropped enqueued command %s", want)
		}
		if got := cmd.commandID(); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	if cmd, ok := m.receive(context.Background()); ok || cmd != nil {
		t.Fatalf("receive on drained closed mailbox = (%v, %v), want (nil, false)", cmd, ok)
	}
	if err := m.enqueue(mkCmd("late")); !errors.Is(err, ErrMailboxClosed) {
		t.Fatalf("enqueue after close err = %v, want ErrMailboxClosed", err)
	}
}

func TestMailboxReceiveCtxCancel(t *testing.T) {
	m := newMailbox(4)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if cmd, ok := m.receive(ctx); ok || cmd != nil {
		t.Fatalf("receive with cancelled ctx = (%v, %v), want (nil, false)", cmd, ok)
	}
	// 已有数据时应优先返回数据，即使 ctx 已取消。
	if err := m.enqueue(mkCmd("a")); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	cmd, ok := m.receive(ctx)
	if !ok || cmd.commandID() != "a" {
		t.Fatalf("receive with cancelled ctx and pending item = (%v, %v), want a", cmd, ok)
	}
}

func TestMailboxReceiveBlocksThenClose(t *testing.T) {
	m := newMailbox(4)
	got := make(chan bool, 1)
	go func() {
		_, ok := m.receive(context.Background())
		got <- ok
	}()
	// 给接收者一点时间进入阻塞。
	time.Sleep(20 * time.Millisecond)
	m.close()
	select {
	case ok := <-got:
		if ok {
			t.Fatalf("blocked receive returned ok=true after close")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("blocked receive did not wake on close")
	}
}

func TestMailboxConcurrentEnqueueNoLoss(t *testing.T) {
	const (
		producers   = 8
		perProducer = 200
		total       = producers * perProducer
	)
	m := newMailbox(64)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	seen := make(map[string]struct{}, total)
	perOrder := make([]int, producers)
	consumerDone := make(chan struct{})

	go func() {
		defer close(consumerDone)
		for {
			cmd, ok := m.receive(ctx)
			if !ok {
				return
			}
			tc, isTC := cmd.(testCommand)
			if !isTC {
				t.Errorf("unexpected command type %T", cmd)
				return
			}
			if tc.n != perOrder[tc.p] {
				t.Errorf("producer %d order: got n=%d, want %d", tc.p, tc.n, perOrder[tc.p])
			}
			perOrder[tc.p] = tc.n + 1
			if _, dup := seen[tc.id]; dup {
				t.Errorf("duplicate command %s", tc.id)
			}
			seen[tc.id] = struct{}{}
		}
	}()

	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				c := testCommand{id: fmt.Sprintf("p%d-%d", p, i), k: cmdSend, p: p, n: i}
				for {
					err := m.enqueue(c)
					if err == nil {
						break
					}
					if !errors.Is(err, ErrMailboxFull) {
						t.Errorf("producer %d: unexpected enqueue err: %v", p, err)
						return
					}
					time.Sleep(50 * time.Microsecond)
				}
			}
		}(p)
	}
	wg.Wait()
	m.close()
	<-consumerDone

	if len(seen) != total {
		t.Fatalf("consumed %d unique commands, want %d", len(seen), total)
	}
	for p, n := range perOrder {
		if n != perProducer {
			t.Fatalf("producer %d delivered %d commands, want %d", p, n, perProducer)
		}
	}
}
