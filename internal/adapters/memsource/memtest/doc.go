// Package memtest is the conformance kit of the memory source family (spec S3
// §4, acceptance 2): one neutral fixture set and one set of assertions that
// every memory source (memory-jsonl, chroma, sqlite-vec, claude-memory,
// engram, qdrant, pgvector, mem0) must pass. It imports "testing" and is used
// only from _test.go files, like net/http/httptest.
//
// A new source plugs in from its own test file:
//
//	func TestConformance(t *testing.T) {
//		memtest.Run(t, memtest.SeedFunc(seed), memtest.Capabilities{
//			Tombstones: true, Updates: true, Vectors: true,
//			Space: domain.VectorSpace{Model: "test-embed", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true},
//		})
//	}
//
// seed builds a fresh fixture store of the source's type under t.TempDir()
// from the given []memtest.Memory and returns a Handle: the source, the
// connection a ReadRequest must carry, Reopen (a new source instance over the
// same store), Apply (writes a later generation: upserts and tombstones),
// ExternalID (the Ref.ExternalID the source must produce for a memory) and
// StoreDir (the directory the read-only check snapshots; empty for a network
// store). Capabilities say what the store can express; a field the store
// cannot carry is listed in Capabilities.Unmapped instead of being faked.
// A store with no change marker sets Capabilities.Rescans: every run then emits
// the whole live state again and the kit checks that unchanged items keep
// their content hash.
// UnknownLayout checks the refusal of a store layout the source does not know.
package memtest
