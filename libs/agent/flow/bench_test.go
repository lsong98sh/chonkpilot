package flow_test

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

func BenchmarkEncodeSnapshot10k(b *testing.B) {
	acts := make([]flow.Activation, 10000)
	for i := range acts {
		acts[i] = flow.Activation{ID: int64(i + 1), Node: "a", Status: flow.ActCompleted, Output: "ok"}
	}
	snap := flow.Snapshot{SchemaVersion: flow.SnapshotSchemaVersion, FlowID: "bench#1", DefID: "bench", Version: 1, Acts: acts}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := flow.EncodeSnapshot(snap); err != nil {
			b.Fatal(err)
		}
	}
}
