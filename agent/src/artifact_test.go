package agent

// artifact_test.go 覆盖 M-P2.4（G10 产物版本化）：
//   - 同名版本递增、快照投影与排序；
//   - artifact_delta 事件只携带元数据（op/version/prev_uri），不塞正文；
//   - resume / fork 恢复与隔离；
//   - durable mailbox 的 artifact_put 重放；
//   - 空 name/uri 在 loop 内以 CodeInvalid 拒绝。

import (
	"context"
	"testing"
	"time"
)

func artifactBy(t *testing.T, list []ArtifactState, name string) ArtifactState {
	t.Helper()
	for _, a := range list {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("artifact %q not found in %+v", name, list)
	return ArtifactState{}
}

func TestPutArtifactVersionsAndSnapshot(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}
	a, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}

	meta := map[string]string{"mime": "text/markdown", "author": "agent"}
	r, err := c.PutArtifact("report.md", "file:///out/report-v1.md",
		WithArtifactSize(128), WithArtifactSHA256("sha-v1"), WithArtifactMeta(meta))
	if err != nil || !r.Accepted {
		t.Fatalf("put v1: %+v %v", r, err)
	}
	// 调用方在 Put 之后修改 meta 不得影响已入队的命令。
	meta["mime"] = "mutated"

	waitFor(t, time.Second, func() bool {
		list := c.ArtifactList()
		return len(list) == 1 && list[0].Version == 1
	})

	r, err = c.PutArtifact("report.md", "file:///out/report-v2.md",
		WithArtifactSize(256), WithArtifactSHA256("sha-v2"), WithArtifactMeta(map[string]string{"mime": "text/markdown"}))
	if err != nil || !r.Accepted {
		t.Fatalf("put v2: %+v %v", r, err)
	}
	r, err = c.PutArtifact("a.md", "file:///out/a.md")
	if err != nil || !r.Accepted {
		t.Fatalf("put a.md: %+v %v", r, err)
	}

	waitFor(t, time.Second, func() bool { return len(c.ArtifactList()) == 2 })

	list := c.ArtifactList()
	if len(list) != 2 {
		t.Fatalf("artifacts = %+v", list)
	}
	// 排序：按 Name。
	if list[0].Name != "a.md" || list[1].Name != "report.md" {
		t.Fatalf("order = %q,%q want a.md,report.md", list[0].Name, list[1].Name)
	}
	if list[0].Version != 1 || list[0].URI != "file:///out/a.md" {
		t.Fatalf("a.md = %+v", list[0])
	}
	rep := list[1]
	if rep.Version != 2 || rep.URI != "file:///out/report-v2.md" {
		t.Fatalf("report.md = %+v", rep)
	}
	if rep.Size != 256 || rep.SHA256 != "sha-v2" {
		t.Fatalf("report.md size/sha = %+v", rep)
	}
	if rep.Meta["mime"] != "text/markdown" || rep.Meta["author"] != "" {
		t.Fatalf("report.md meta = %+v (want only mime; first put meta must not leak)", rep.Meta)
	}
	if rep.UpdatedAt.IsZero() {
		t.Fatalf("report.md updated_at is zero")
	}

	snap := c.Snapshot()
	if len(snap.Artifacts) != 2 {
		t.Fatalf("snapshot artifacts = %+v", snap.Artifacts)
	}
	if snap.Chat.Artifacts != 2 {
		t.Fatalf("chat.artifacts = %d, want 2", snap.Chat.Artifacts)
	}
	for i := range snap.Artifacts {
		if snap.Artifacts[i].Name != list[i].Name || snap.Artifacts[i].Version != list[i].Version {
			t.Fatalf("snapshot projection[%d] = %+v, list = %+v", i, snap.Artifacts[i], list[i])
		}
	}
	// 产物不进消息历史。
	if len(snap.Messages) != 0 {
		t.Fatalf("artifacts must not append messages: %+v", snap.Messages)
	}

	// 返回副本：改 Meta 不影响内部状态。
	snap.Artifacts[1].Meta["mime"] = "hacked"
	if got := artifactBy(t, c.ArtifactList(), "report.md"); got.Meta["mime"] != "text/markdown" {
		t.Fatalf("ArtifactList must return copies, got meta %+v", got.Meta)
	}
}

func TestArtifactDeltaEvents(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	if r, err := c.PutArtifact("out.md", "file:///v1", WithArtifactSize(10), WithArtifactSHA256("h1")); err != nil || !r.Accepted {
		t.Fatalf("put v1: %+v %v", r, err)
	}
	if r, err := c.PutArtifact("out.md", "file:///v2", WithArtifactSize(20), WithArtifactSHA256("h2")); err != nil || !r.Accepted {
		t.Fatalf("put v2: %+v %v", r, err)
	}

	var (
		deltas  []ArtifactDelta
		lastSeq uint64
		sawMsg  bool
	)
	timeout := time.After(2 * time.Second)
	for len(deltas) < 2 {
		select {
		case ev, ok := <-sub.C:
			if !ok {
				t.Fatal("subscription closed")
			}
			if lastSeq != 0 && ev.Seq <= lastSeq {
				t.Fatalf("event seq not monotonic: %d after %d", ev.Seq, lastSeq)
			}
			lastSeq = ev.Seq
			if ev.Type == EventMessage {
				sawMsg = true
			}
			if ev.Type != EventArtifactDelta {
				continue
			}
			d, ok := ev.Data.(ArtifactDelta)
			if !ok {
				t.Fatalf("artifact_delta payload type = %T", ev.Data)
			}
			deltas = append(deltas, d)
		case <-timeout:
			t.Fatalf("timed out waiting for artifact_delta, got %+v", deltas)
		}
	}

	if sawMsg {
		t.Fatal("artifact put must not emit message_committed")
	}
	if deltas[0].Name != "out.md" || deltas[0].Op != "put" || deltas[0].Version != 1 ||
		deltas[0].URI != "file:///v1" || deltas[0].PrevURI != "" ||
		deltas[0].Size != 10 || deltas[0].SHA256 != "h1" {
		t.Fatalf("delta[0] = %+v", deltas[0])
	}
	if deltas[1].Version != 2 || deltas[1].URI != "file:///v2" || deltas[1].PrevURI != "file:///v1" ||
		deltas[1].Size != 20 || deltas[1].SHA256 != "h2" {
		t.Fatalf("delta[1] = %+v", deltas[1])
	}
}

func TestArtifactResumeAndFork(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	a1, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := a1.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	chatID := c1.ID()
	if r, err := c1.PutArtifact("report.md", "file:///r1",
		WithArtifactSize(11), WithArtifactSHA256("h1"), WithArtifactMeta(map[string]string{"mime": "text/markdown"})); err != nil || !r.Accepted {
		t.Fatalf("put: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c1.ArtifactList()) == 1 })
	if err := a1.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	a2, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(ctx, chatID, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	restored := c2.ArtifactList()
	if len(restored) != 1 {
		t.Fatalf("restored artifacts = %+v", restored)
	}
	if restored[0].Name != "report.md" || restored[0].Version != 1 || restored[0].URI != "file:///r1" ||
		restored[0].Size != 11 || restored[0].SHA256 != "h1" || restored[0].Meta["mime"] != "text/markdown" {
		t.Fatalf("restored artifact = %+v", restored[0])
	}
	if got := c2.State().Artifacts; got != 1 {
		t.Fatalf("restored ChatState.Artifacts = %d", got)
	}

	forked, err := a2.ForkChat(ctx, chatID, ForkPoint{})
	if err != nil {
		t.Fatal(err)
	}
	fl := forked.ArtifactList()
	if len(fl) != 1 || fl[0].Name != "report.md" || fl[0].Version != 1 {
		t.Fatalf("fork artifacts = %+v", fl)
	}

	// Fork 上同名 put → v2；原 chat 仍是 v1（独立）。
	if r, err := forked.PutArtifact("report.md", "file:///r2"); err != nil || !r.Accepted {
		t.Fatalf("fork put: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool {
		l := forked.ArtifactList()
		return len(l) == 1 && l[0].Version == 2
	})
	if got := artifactBy(t, c2.ArtifactList(), "report.md"); got.Version != 1 || got.URI != "file:///r1" {
		t.Fatalf("original changed by fork put: %+v", got)
	}

	// 原 chat 新增产物，fork 不可见。
	if r, err := c2.PutArtifact("only-original.md", "file:///o1"); err != nil || !r.Accepted {
		t.Fatalf("original put: %+v %v", r, err)
	}
	waitFor(t, time.Second, func() bool { return len(c2.ArtifactList()) == 2 })
	if len(forked.ArtifactList()) != 1 {
		t.Fatalf("fork saw original-only artifact: %+v", forked.ArtifactList())
	}

	// Meta 独立：改 fork 的副本不影响原 chat。
	if fl := forked.ArtifactList(); len(fl) == 1 {
		if fl[0].Meta != nil {
			fl[0].Meta["mime"] = "fork-only"
		}
	}
	if got := artifactBy(t, c2.ArtifactList(), "report.md"); got.Meta["mime"] != "text/markdown" {
		t.Fatalf("fork mutation leaked into original: %+v", got.Meta)
	}
}

func TestArtifactDurableReplay(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := Scope{Tenant: "t", Project: "p", User: "u"}

	a1, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := a1.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageExternal, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	chatID := c1.ID()
	if err := a1.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	cmd := &artifactCmd{
		commandBase: commandBase{ID: "cmd_artifact_seed", Kind: cmdArtifactPut},
		name:        "report.md",
		uri:         "file:///replayed",
		size:        42,
		sha256:      "sha-replayed",
		meta:        map[string]string{"origin": "replay"},
	}
	kind, payload, err := encodeCommand(cmd)
	if err != nil {
		t.Fatalf("encode artifact_put: %v", err)
	}
	if kind != string(cmdArtifactPut) {
		t.Fatalf("kind = %q", kind)
	}
	if err := store.AppendCommand(ctx, scope, chatID, CommandRecord{
		ID: "cmd_artifact_seed", ChatID: chatID, Kind: kind, Payload: payload, CreatedAt: time.Unix(1, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if recs, err := store.LoadCommands(ctx, scope, chatID); err != nil || len(recs) != 1 {
		t.Fatalf("seeded commands = %+v %v", recs, err)
	}

	a2, err := Init(Config{Store: store}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Shutdown(context.Background())
	c2, err := a2.ResumeChat(ctx, chatID, WithScope(scope))
	if err != nil {
		t.Fatal(err)
	}

	waitFor(t, time.Second, func() bool { return len(c2.ArtifactList()) == 1 })
	got := artifactBy(t, c2.ArtifactList(), "report.md")
	if got.Version != 1 || got.URI != "file:///replayed" || got.Size != 42 || got.SHA256 != "sha-replayed" ||
		got.Meta["origin"] != "replay" {
		t.Fatalf("replayed artifact = %+v", got)
	}
	// 处理完成后 splice 行必须删除（命令日志空）。
	waitFor(t, time.Second, func() bool {
		recs, err := store.LoadCommands(ctx, scope, chatID)
		return err == nil && len(recs) == 0
	})
}

func TestArtifactPutRejectsEmpty(t *testing.T) {
	a, err := Init(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	c, err := a.CreateChat([]Target{{Agent: "default"}}, ChatOptions{Storage: StorageMemory})
	if err != nil {
		t.Fatal(err)
	}
	sub := c.Subscribe()
	defer sub.Close()

	if r, err := c.PutArtifact("", "file:///x"); err != nil || !r.Accepted {
		t.Fatalf("put empty name: %+v %v (mailbox 接受，loop 内拒绝)", r, err)
	}
	if r, err := c.PutArtifact("x", ""); err != nil || !r.Accepted {
		t.Fatalf("put empty uri: %+v %v", r, err)
	}

	rejected := 0
	timeout := time.After(2 * time.Second)
	for rejected < 2 {
		select {
		case ev, ok := <-sub.C:
			if !ok {
				t.Fatal("subscription closed")
			}
			if ev.Type == EventArtifactDelta {
				t.Fatalf("invalid artifact produced delta: %+v", ev.Data)
			}
			if ev.Type != EventCommandRejected {
				continue
			}
			payload, ok := ev.Data.(CommandRejected)
			if !ok {
				t.Fatalf("command_rejected payload = %T", ev.Data)
			}
			if payload.Code != CodeInvalid {
				t.Fatalf("reject code = %q, want %q", payload.Code, CodeInvalid)
			}
			rejected++
		case <-timeout:
			t.Fatalf("timed out waiting for rejections, got %d", rejected)
		}
	}

	if got := c.ArtifactList(); len(got) != 0 {
		t.Fatalf("invalid puts produced artifacts: %+v", got)
	}
	if got := c.State().Artifacts; got != 0 {
		t.Fatalf("ChatState.Artifacts = %d, want 0", got)
	}
}
