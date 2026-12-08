package bond

import (
	"testing"
)

// BenchmarkAnswerSpaceTimeFieldConfig measures the absolute cost of answering ONE bond
// challenge at the FIELD config — BondLabelSamples=64 (core/node/node.go DefaultConfig) —
// on this machine's single core. This is the per-answer cost the throughput analysis
// needs: under honest 12-validator
// operation each node answers ~one challenge per peer per audit window (~11 evals / 30s
// window), so per-eval-cost × evals-per-window vs the 30s window is the actual
// single-goroutine saturation condition. Sizes bracket the field (sybils 1 MiB, anchors
// 64 MiB).
func BenchmarkAnswerSpaceTimeFieldConfig(b *testing.B) {
	const fieldK = 64 // BondLabelSamples default
	for _, size := range []int64{1 << 20, 64 << 20} {
		c := Seal(pk(1), size)
		b.Run(sizeLabel(size), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				ans, ok := c.AnswerSpaceTime(uint64(i)+1, fieldK)
				if !ok || len(ans.SeedLabel) != LabelSize {
					b.Fatal("answer failed")
				}
			}
		})
	}
}
