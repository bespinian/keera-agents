package store

import (
	"context"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/id"
)

func TestUsageJoinsTasksAndMachineTimePerDay(t *testing.T) {
	st := openTest(t)
	ctx := context.Background()
	zurich, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, zurich)
	at := Buckets(now.Add(-48*time.Hour), now, true, zurich)

	scout := newAgent(t, st, "org_a", "Scout")
	idle := newAgent(t, st, "org_a", "Idle")
	stranger := newAgent(t, st, "org_b", "Stranger")
	task := func(a Agent, created time.Time, state string) {
		t.Helper()
		task, err := st.CreateTask(ctx, Task{ID: id.New("tsk"), OrgID: a.OrgID, AgentID: a.ID, Source: "api", Prompt: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.pool.Exec(ctx, `UPDATE tasks SET created_at = $2, state = $3 WHERE id = $1`,
			task.ID, created, state); err != nil {
			t.Fatal(err)
		}
	}
	machine := func(a Agent, hour time.Time, seconds int64) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, `INSERT INTO machine_usage (agent_id, org_id, hour,
			cpu_milli_seconds, memory_mib_seconds, disk_mib_seconds) VALUES ($1, $2, $3, $4, $4, $4)`,
			a.ID, a.OrgID, hour, seconds); err != nil {
			t.Fatal(err)
		}
	}
	// 23:30 UTC on the 16th is the 17th in Zurich.
	task(scout, time.Date(2026, 11, 16, 23, 30, 0, 0, time.UTC), "succeeded")
	task(scout, now.Add(-time.Hour), "failed")
	task(scout, now.Add(-5*24*time.Hour), "succeeded") // before the window
	task(stranger, now.Add(-time.Hour), "succeeded")
	machine(scout, time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC), 60)
	machine(idle, time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC), 30)
	machine(stranger, time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC), 90)

	points, err := st.Usage(ctx, "org_a", at[0], true, zurich)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 {
		t.Fatalf("%d points, want 2: %+v", len(points), points)
	}
	first, second := points[0], points[1]
	if first.AgentID != idle.ID || first.Tasks != 0 || first.CPUMilliSeconds != 30 ||
		!first.At.Equal(time.Date(2026, 11, 16, 0, 0, 0, 0, zurich)) {
		t.Errorf("the 16th: %+v", first)
	}
	if second.AgentID != scout.ID || second.Tasks != 2 || second.Failed != 1 || second.CPUMilliSeconds != 60 ||
		second.Name != "Scout" || second.OwnerEmail != "ada@example.ch" ||
		!second.At.Equal(time.Date(2026, 11, 17, 0, 0, 0, 0, zurich)) {
		t.Errorf("the 17th: %+v", second)
	}
}

func TestBucketsCountFromTheBucketSinceIsIn(t *testing.T) {
	zurich, _ := time.LoadLocation("Europe/Zurich")
	now := time.Date(2026, 11, 17, 12, 30, 0, 0, zurich)
	days := Buckets(now.Add(-48*time.Hour-time.Minute), now, true, zurich)
	if len(days) != 3 || !days[0].Equal(time.Date(2026, 11, 15, 0, 0, 0, 0, zurich)) {
		t.Errorf("days: %v", days)
	}
	hours := Buckets(now.Add(-2*time.Hour), now, false, zurich)
	if len(hours) != 3 || !hours[2].Equal(time.Date(2026, 11, 17, 12, 0, 0, 0, zurich)) {
		t.Errorf("hours: %v", hours)
	}
}
