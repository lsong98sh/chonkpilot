package agent

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"testing"
)

// commandKindDecl 匹配 types.go 里 `cmdXxx commandKind = "..."` 的声明。
var commandKindDecl = regexp.MustCompile(`(?m)^\s*(cmd\w+)\s+commandKind\s*=\s*"([^"]+)"`)

// declaredCommandKinds 扫描 types.go，返回源码中声明的全部 kind。
// 用源码扫描而不是手写清单：新增常量而漏登记规格表时，测试会直接失败。
func declaredCommandKinds(t *testing.T) map[commandKind]string {
	t.Helper()
	raw, err := os.ReadFile("types.go")
	if err != nil {
		t.Fatalf("read types.go: %v", err)
	}
	out := map[commandKind]string{}
	for _, m := range commandKindDecl.FindAllStringSubmatch(string(raw), -1) {
		out[commandKind(m[2])] = m[1]
	}
	if len(out) == 0 {
		t.Fatal("no commandKind declarations found in types.go")
	}
	return out
}

// TestCommandSpecsClosure 保证规格表与 types.go 的常量集合双向一致：
// 每个常量都有规格，每条规格都对应真实常量（没有遗留的幽灵行）。
func TestCommandSpecsClosure(t *testing.T) {
	declared := declaredCommandKinds(t)

	var missing []string
	for kind, name := range declared {
		if _, ok := commandSpecs[kind]; !ok {
			missing = append(missing, name+" ("+string(kind)+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("command kinds without spec: %v", missing)
	}

	var stale []string
	for kind := range commandSpecs {
		if _, ok := declared[kind]; !ok {
			stale = append(stale, string(kind))
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Fatalf("specs without a declared kind (stale rows): %v", stale)
	}
}

// TestCommandSpecsShape 校验每条规格的形态约束（init 在生产期 panic，这里让
// CI 在没有 panic 的情况下也能给出可读失败）。
func TestCommandSpecsShape(t *testing.T) {
	for kind, spec := range commandSpecs {
		if spec.handle == nil {
			t.Errorf("%s: nil handler", kind)
		}
		if (spec.codec.encode == nil) != (spec.codec.decode == nil) {
			t.Errorf("%s: half codec (encode=%v decode=%v)", kind, spec.codec.encode != nil, spec.codec.decode != nil)
		}
		if spec.change && spec.archived {
			t.Errorf("%s: change and archived are mutually exclusive", kind)
		}
	}
}

// TestCommandSpecsSemanticsSnapshot 冻结“变更类 / 归档放行”的语义集合。
// 这是归档 gate（G16）的行为契约：改动必须显式更新此测试，避免无意放宽。
func TestCommandSpecsSemanticsSnapshot(t *testing.T) {
	wantChange := []commandKind{
		cmdSend, cmdStop, cmdRetry, cmdResumeTurn,
		cmdInboxRemove, cmdInboxRecall, cmdInboxDiscard, cmdInboxPromote, cmdInboxRevert, cmdInboxUpdate,
		cmdToolDetach, cmdToolCancel, cmdTaskCancel,
		cmdAskOpen, cmdAskAnswer, cmdAskCancel,
		cmdAddMember, cmdRemoveMember, cmdUpdateMember,
		cmdArtifactPut, cmdToolResult,
	}
	wantArchived := []commandKind{cmdArchive, cmdDelete}

	assertKindSet(t, "change", wantChange)
	assertKindSet(t, "archived", wantArchived)
}

func assertKindSet(t *testing.T, field string, want []commandKind) {
	t.Helper()
	wantSet := make(map[commandKind]bool, len(want))
	for _, k := range want {
		wantSet[k] = true
	}
	var got []string
	for kind, spec := range commandSpecs {
		on := spec.change
		if field == "archived" {
			on = spec.archived
		}
		if on {
			got = append(got, string(kind))
		}
		if on != wantSet[kind] {
			t.Errorf("%s.%s = %v, want %v", kind, field, on, wantSet[kind])
		}
	}
	if len(got) != len(want) {
		sort.Strings(got)
		t.Errorf("%s count = %d (%v), want %d", field, len(got), got, len(want))
	}
}

// TestCommandSpecsDurableRoundTrip 让规格表自身承担往返契约：
// 每个 durable kind 的 codec 必须满足 decode(encode(cmd)) 类型与载荷一致。
// 新命令只要在表里登记 codec，就自动获得这条保护（无需再改 durable_test 的清单）。
func TestCommandSpecsDurableRoundTrip(t *testing.T) {
	for kind, spec := range commandSpecs {
		if !spec.durable() {
			continue
		}
		cmd := probeCommand(kind)
		if cmd == nil {
			t.Errorf("%s: durable kind has no probeCommand entry", kind)
			continue
		}
		raw, err := spec.codec.encode(cmd)
		if err != nil {
			t.Errorf("%s: encode: %v", kind, err)
			continue
		}
		got, err := spec.codec.decode(commandBase{Kind: kind}, raw)
		if err != nil {
			t.Errorf("%s: decode: %v", kind, err)
			continue
		}
		if got.kind() != kind {
			t.Errorf("%s: decoded kind = %q", kind, got.kind())
		}
		if typeName(cmd) != typeName(got) {
			t.Errorf("%s: decoded type = %s, want %s", kind, typeName(got), typeName(cmd))
		}
	}
}

func typeName(cmd command) string {
	if cmd == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%T", cmd)
}

// probeCommand 给每个 kind 造一个零值命令，仅用于 codec 往返与类型一致性检查。
// 这是全仓唯一按 kind 枚举的地方（测试数据），因此必须与规格表同步——
// 漏掉会由 TestCommandSpecsDurableRoundTrip 直接报出来。
func probeCommand(kind commandKind) command {
	base := commandBase{Kind: kind}
	switch kind {
	case cmdSend:
		return &sendCmd{commandBase: base}
	case cmdStop:
		return &stopCmd{commandBase: base}
	case cmdRetry:
		return &retryCmd{commandBase: base}
	case cmdResumeTurn:
		return &resumeTurnCmd{commandBase: base}
	case cmdInboxRemove, cmdInboxRecall, cmdInboxDiscard, cmdInboxPromote, cmdInboxRevert, cmdInboxUpdate:
		return &inboxCmd{commandBase: base}
	case cmdToolDetach, cmdToolCancel:
		return &toolCmd{commandBase: base}
	case cmdToolResult:
		return &toolResultCmd{commandBase: base}
	case cmdTaskCancel:
		return &taskCmd{commandBase: base}
	case cmdAskOpen, cmdAskAnswer, cmdAskCancel:
		return &askCmd{commandBase: base}
	case cmdAddMember, cmdRemoveMember, cmdUpdateMember:
		return &memberCmd{commandBase: base}
	case cmdArchive, cmdDelete:
		return &lifecycleCmd{commandBase: base}
	case cmdArtifactPut:
		return &artifactCmd{commandBase: base}
	default:
		return nil
	}
}

// TestCommandSpecsInternalNotDurable 冻结内部命令集合：这些命令不得进入命令
// 日志（效果由状态重新派生，而不是重放）。
func TestCommandSpecsInternalNotDurable(t *testing.T) {
	internal := []commandKind{
		cmdKick, cmdFork, cmdShutdown,
		cmdAskTimeout,
		cmdTurnDone, cmdTurnUpdate, cmdTaskPoll, cmdTaskPollDone,
	}
	for _, kind := range internal {
		spec, ok := commandSpecs[kind]
		if !ok {
			t.Errorf("%s: missing spec", kind)
			continue
		}
		if spec.durable() {
			t.Errorf("%s: must not be durable", kind)
		}
		if _, _, err := encodeCommand(probeCommandOrBase(kind)); err == nil {
			t.Errorf("%s: encodeCommand should return errNotDurable", kind)
		}
	}
}

func probeCommandOrBase(kind commandKind) command {
	if cmd := probeCommand(kind); cmd != nil {
		return cmd
	}
	return &commandBase{Kind: kind}
}
