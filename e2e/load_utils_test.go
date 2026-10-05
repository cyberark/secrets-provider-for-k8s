//go:build e2e
// +build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// percentileInt64
// ---------------------------------------------------------------------------

func TestPercentileInt64(t *testing.T) {
	tests := []struct {
		name string
		vals []int64
		p    float64
		want int64
	}{
		// Edge cases
		{name: "empty", vals: []int64{}, p: 95, want: 0},
		{name: "single element", vals: []int64{42}, p: 50, want: 42},
		{name: "single element p95", vals: []int64{42}, p: 95, want: 42},

		// Two-element slice — nearest-rank: ceil(p/100 * 2) - 1
		{name: "two elements p50", vals: []int64{10, 20}, p: 50, want: 10},
		{name: "two elements p95", vals: []int64{10, 20}, p: 95, want: 20},

		// Odd-length
		{name: "five elements p50", vals: []int64{5, 3, 1, 4, 2}, p: 50, want: 3},
		{name: "five elements p100", vals: []int64{5, 3, 1, 4, 2}, p: 100, want: 5},
		{name: "five elements p0 (floor idx)", vals: []int64{5, 3, 1, 4, 2}, p: 0, want: 1},

		// Even-length
		{name: "four elements p25", vals: []int64{40, 10, 30, 20}, p: 25, want: 10},
		{name: "four elements p75", vals: []int64{40, 10, 30, 20}, p: 75, want: 30},
		{name: "four elements p95", vals: []int64{40, 10, 30, 20}, p: 95, want: 40},

		// Ten-element slice — spot-checks against nearest-rank formula
		{name: "ten elements p90", vals: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, p: 90, want: 9},
		{name: "ten elements p95", vals: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, p: 95, want: 10},
		{name: "ten elements p50", vals: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, p: 50, want: 5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// percentileInt64 sorts in-place; pass a copy so test cases are independent.
			vals := make([]int64, len(tc.vals))
			copy(vals, tc.vals)
			got := percentileInt64(vals, tc.p)
			assert.Equal(t, tc.want, got)
		})
	}
}

// ---------------------------------------------------------------------------
// computeMetricsSummary
// ---------------------------------------------------------------------------

func makesamples(cpus, mems []int64, base time.Time, stepS int) []ResourceSample {
	s := make([]ResourceSample, len(cpus))
	for i := range cpus {
		s[i] = ResourceSample{
			At:            base.Add(time.Duration(i*stepS) * time.Second),
			CPUMillicores: cpus[i],
			MemoryMiB:     mems[i],
		}
	}
	return s
}

func TestComputeMetricsSummary(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("empty samples returns zero summary", func(t *testing.T) {
		s := computeMetricsSummary(nil, time.Time{})
		assert.Equal(t, MetricsSummary{}, s)
	})

	t.Run("single sample zero cutoff uses fallback", func(t *testing.T) {
		samples := makesamples([]int64{100}, []int64{50}, base, 5)
		s := computeMetricsSummary(samples, time.Time{})
		assert.Equal(t, int64(100), s.PeakCPUMillicores)
		assert.Equal(t, int64(50), s.PeakMemoryMiB)
		assert.Equal(t, 1, s.SampleCount)
		assert.Equal(t, 1, s.SteadySampleCount) // fallback: latter half of 1 = all 1
	})

	t.Run("cutoff splits spike from steady window", func(t *testing.T) {
		// 6 samples at t+0…t+25s; cutoff after sample 3 (t+15s)
		cpus := []int64{500, 400, 300, 50, 60, 55}
		mems := []int64{200, 190, 180, 100, 110, 105}
		cutoff := base.Add(15 * time.Second) // after index 3 (t+15s exactly, so After excludes it)
		samples := makesamples(cpus, mems, base, 5)
		s := computeMetricsSummary(samples, cutoff)

		// All-window peak
		assert.Equal(t, int64(500), s.PeakCPUMillicores)
		assert.Equal(t, int64(200), s.PeakMemoryMiB)
		assert.Equal(t, 6, s.SampleCount)

		// Steady window: samples at t+20s, t+25s (cpu=60,55; mem=110,105)
		assert.Equal(t, 2, s.SteadySampleCount)
		assert.Equal(t, int64(57), s.SteadyMeanCPUMillicores) // (60+55)/2 = 57
		assert.Equal(t, int64(107), s.SteadyMeanMemoryMiB)    // (110+105)/2 = 107
	})

	t.Run("no samples after cutoff triggers latter-half fallback", func(t *testing.T) {
		cpus := []int64{100, 200, 300, 400}
		mems := []int64{10, 20, 30, 40}
		// Cutoff is in the future — no samples after it.
		cutoff := base.Add(1 * time.Hour)
		samples := makesamples(cpus, mems, base, 5)
		s := computeMetricsSummary(samples, cutoff)

		// Fallback: latter half = samples[2:] → cpu 300,400; mem 30,40
		assert.Equal(t, 2, s.SteadySampleCount)
		assert.Equal(t, int64(350), s.SteadyMeanCPUMillicores)
		assert.Equal(t, int64(35), s.SteadyMeanMemoryMiB)
	})

	t.Run("zero cutoff uses latter-half fallback", func(t *testing.T) {
		cpus := []int64{10, 20, 30, 40, 50, 60}
		mems := []int64{1, 2, 3, 4, 5, 6}
		samples := makesamples(cpus, mems, base, 5)
		s := computeMetricsSummary(samples, time.Time{}) // zero cutoff

		// len=6, half=3, steady = samples[3:] → cpu 40,50,60; mem 4,5,6
		assert.Equal(t, 3, s.SteadySampleCount)
		assert.Equal(t, int64(50), s.SteadyMeanCPUMillicores) // (40+50+60)/3 = 50
	})

	t.Run("p95 cpu uses all samples", func(t *testing.T) {
		// 10 samples, cpu 1..10 → P95 nearest-rank = 10
		cpus := []int64{5, 3, 1, 9, 7, 2, 8, 6, 10, 4}
		mems := make([]int64, len(cpus))
		samples := makesamples(cpus, mems, base, 5)
		s := computeMetricsSummary(samples, time.Time{})
		assert.Equal(t, int64(10), s.P95CPUMillicores)
	})
}

// ---------------------------------------------------------------------------
// appendLoadTestResult
// ---------------------------------------------------------------------------

func TestAppendLoadTestResult(t *testing.T) {
	dir := t.TempDir()

	makeResult := func(id string) LoadTestResult {
		return LoadTestResult{
			RunID:     id,
			Mode:      "standalone",
			Timestamp: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}
	}

	readResults := func(t *testing.T, dir string) []LoadTestResult {
		t.Helper()
		// appendLoadTestResult stores all results in a single file whose path is
		// cached in the package-level loadTestOutputFile var. Reset it between
		// test subtests by pointing at the same dir but a fresh package-level state.
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1, "expected exactly one results file in %s", dir)
		data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
		require.NoError(t, err)
		var results []LoadTestResult
		require.NoError(t, json.Unmarshal(data, &results))
		return results
	}

	t.Run("creates file and appends first result", func(t *testing.T) {
		subDir := filepath.Join(dir, "first")
		// Reset package-level output file path so this subtest gets a fresh file.
		loadTestOutputMu.Lock()
		loadTestOutputFile = ""
		loadTestOutputMu.Unlock()

		require.NoError(t, appendLoadTestResult(makeResult("r1"), subDir))

		got := readResults(t, subDir)
		require.Len(t, got, 1)
		assert.Equal(t, "r1", got[0].RunID)
	})

	t.Run("appends to existing file preserving prior results", func(t *testing.T) {
		subDir := filepath.Join(dir, "multi")
		loadTestOutputMu.Lock()
		loadTestOutputFile = ""
		loadTestOutputMu.Unlock()

		require.NoError(t, appendLoadTestResult(makeResult("r1"), subDir))
		require.NoError(t, appendLoadTestResult(makeResult("r2"), subDir))
		require.NoError(t, appendLoadTestResult(makeResult("r3"), subDir))

		got := readResults(t, subDir)
		require.Len(t, got, 3)
		assert.Equal(t, "r1", got[0].RunID)
		assert.Equal(t, "r2", got[1].RunID)
		assert.Equal(t, "r3", got[2].RunID)
	})

	t.Run("round-trip preserves all fields", func(t *testing.T) {
		subDir := filepath.Join(dir, "roundtrip")
		loadTestOutputMu.Lock()
		loadTestOutputFile = ""
		loadTestOutputMu.Unlock()

		syncTime := 12.5
		rotTime := 8.3
		in := LoadTestResult{
			RunID:                    "s-1ns-150",
			Mode:                     "standalone",
			SecretsPerNS:             150,
			K8sSecrets:               150,
			ConjurVarsPerSecret:      1,
			RefreshIntervalS:         10,
			Namespaces:               1,
			Timestamp:                time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
			PeakCPUMillicores:        800,
			PeakMemoryMiB:            256,
			P95CPUMillicores:         600,
			SteadyStateCPUMillicores: 120,
			SteadyStateMemoryMiB:     210,
			SteadyP50CPUMillicores:   115,
			SteadyP95MemoryMiB:       230,
			SampleCount:              60,
			SteadySampleCount:        20,
			TimeToReadyS:             &syncTime,
			RotationTimeS:            &rotTime,
		}
		require.NoError(t, appendLoadTestResult(in, subDir))

		got := readResults(t, subDir)
		require.Len(t, got, 1)
		out := got[0]
		assert.Equal(t, in.RunID, out.RunID)
		assert.Equal(t, in.PeakCPUMillicores, out.PeakCPUMillicores)
		assert.Equal(t, in.SteadyP95MemoryMiB, out.SteadyP95MemoryMiB)
		assert.InDelta(t, syncTime, *out.TimeToReadyS, 0.001)
		assert.InDelta(t, rotTime, *out.RotationTimeS, 0.001)
	})
}
