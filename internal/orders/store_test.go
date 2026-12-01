package orders

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStoreLifecycle(t *testing.T) {
	s := NewStore(3)

	id1 := s.Begin(Record{Account: "a", Amount: "1"})
	id2 := s.Begin(Record{Account: "b"})
	if id1 == 0 || id2 != id1+1 {
		t.Fatalf("ids = %d, %d; want consecutive non-zero ids", id1, id2)
	}

	s.Update(id1, func(r *Record) {
		r.Status = StatusSuccess
		r.Code = "0"
		r.Message = "ok"
		r.Attempts = 1
		r.HTTPStatus = 200
	})

	list := s.List(10)
	if len(list) != 2 {
		t.Fatalf("List = %d records, want 2", len(list))
	}
	// Newest first.
	if list[0].ID != id2 || list[0].Account != "b" {
		t.Fatalf("newest record = %+v, want id=%d account=b", list[0], id2)
	}
	got := list[1]
	if got.Status != StatusSuccess || got.Code != "0" || got.Message != "ok" ||
		got.Attempts != 1 || got.HTTPStatus != 200 {
		t.Fatalf("updated record = %+v", got)
	}
	if got.DurationMS < 0 {
		t.Fatalf("DurationMS = %d, want >= 0", got.DurationMS)
	}

	// Ring cap: a is dropped once a fourth record is added.
	s.Begin(Record{Account: "c"})
	s.Begin(Record{Account: "d"})
	list = s.List(10)
	if len(list) != 3 {
		t.Fatalf("List after cap = %d records, want 3", len(list))
	}
	if list[0].Account != "d" || list[2].Account != "b" {
		t.Fatalf("ring contents = %v, want [d c b]", []string{list[0].Account, list[1].Account, list[2].Account})
	}
}

func TestStoreNilAndUnknown(t *testing.T) {
	var s *Store
	if id := s.Begin(Record{}); id != 0 {
		t.Fatalf("nil store Begin = %d, want 0", id)
	}
	s.Update(42, func(*Record) { t.Fatal("nil store must not call fn") })
	if got := s.List(10); got == nil || len(got) != 0 {
		t.Fatalf("nil store List = %v, want empty slice", got)
	}

	real := NewStore(2)
	real.Update(999, func(*Record) { t.Fatal("unknown id must not call fn") })
}

func TestStoreConcurrent(t *testing.T) {
	s := NewStore(100)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				id := s.Begin(Record{Account: "a"})
				s.Update(id, func(r *Record) {
					r.Status = StatusSuccess
					r.Attempts = 1
				})
				_ = s.List(10)
			}
		}()
	}
	wg.Wait()

	if got := len(s.List(1000)); got != 100 {
		t.Fatalf("records = %d, want the ring cap 100", got)
	}
}

// ── persistence ──

func TestPersistentStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")

	s := NewPersistentStore(10, path)
	id := s.Begin(Record{Account: "a", Amount: "1", Strategy: "st"})
	s.Update(id, func(r *Record) {
		r.Status = StatusSuccess
		r.Code = "0"
		r.Message = "ok"
		r.Attempts = 1
	})
	s.Begin(Record{Account: "b"})
	s.Close()

	s2 := NewPersistentStore(10, path)
	defer s2.Close()

	list := s2.List(10)
	if len(list) != 2 {
		t.Fatalf("reloaded %d records, want 2", len(list))
	}
	if list[0].Account != "b" || list[0].Status != StatusPending {
		t.Fatalf("newest = %+v, want pending b", list[0])
	}
	if list[1].Account != "a" || list[1].Status != StatusSuccess || list[1].Code != "0" {
		t.Fatalf("older = %+v, want successful a", list[1])
	}

	// The id sequence must continue after a restart.
	if next := s2.Begin(Record{Account: "c"}); next <= id {
		t.Fatalf("id after reload = %d, want > %d", next, id)
	}
}

func TestPersistentStoreTrimsToMax(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")

	s := NewPersistentStore(2, path)
	for i := 0; i < 5; i++ {
		s.Begin(Record{Account: fmt.Sprintf("a%d", i)})
	}
	s.Close()

	s2 := NewPersistentStore(2, path)
	defer s2.Close()

	list := s2.List(10)
	if len(list) != 2 {
		t.Fatalf("reloaded %d records, want the cap 2", len(list))
	}
	if list[0].Account != "a4" || list[1].Account != "a3" {
		t.Fatalf("reloaded %q/%q, want a4/a3", list[0].Account, list[1].Account)
	}
}

func TestPersistentStoreCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")
	if err := os.WriteFile(path, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}

	s := NewPersistentStore(5, path)
	if got := len(s.List(10)); got != 0 {
		t.Fatalf("corrupt file loaded %d records, want 0", got)
	}
	s.Begin(Record{Account: "x"})
	s.Close()

	s2 := NewPersistentStore(5, path)
	defer s2.Close()
	if got := len(s2.List(10)); got != 1 {
		t.Fatalf("after recovery got %d records, want 1", got)
	}
}

func TestPersistentStoreCloseIsSafe(t *testing.T) {
	var nilStore *Store
	nilStore.Close()

	mem := NewStore(5)
	mem.Close() // in-memory store: no-op

	s := NewPersistentStore(5, filepath.Join(t.TempDir(), "orders.json"))
	s.Close()
	s.Close() // idempotent
}

// The production cap is 200: neither memory nor the JSON file may grow past it.
func TestPersistentStoreKeepsAtMost200(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")

	s := NewPersistentStore(200, path)
	for i := 0; i < 250; i++ {
		s.Begin(Record{Account: fmt.Sprintf("a%d", i)})
	}
	s.Close()

	s2 := NewPersistentStore(200, path)
	defer s2.Close()

	list := s2.List(1000)
	if len(list) != 200 {
		t.Fatalf("kept %d records, want 200", len(list))
	}
	if list[0].Account != "a249" || list[199].Account != "a50" {
		t.Fatalf("kept %q..%q, want a249..a50", list[0].Account, list[199].Account)
	}
}

func TestFindMatchAndSetResult(t *testing.T) {
	now := time.Now()
	s := NewStore(10)

	id := s.Begin(Record{TaskID: "bn1", Account: "bn1", Amount: "125", Period: "30m"})
	s.Update(id, func(r *Record) { r.Time = now.Add(-time.Second); r.Status = StatusSuccess })

	// Wrong amount, task or time window must not match.
	if _, _, ok := s.FindMatch("bn1", 100, now, 30*time.Second); ok {
		t.Fatal("matched a different amount")
	}
	if _, _, ok := s.FindMatch("bn2", 125, now, 30*time.Second); ok {
		t.Fatal("matched a different task")
	}
	if _, _, ok := s.FindMatch("bn1", 125, now.Add(time.Hour), 30*time.Second); ok {
		t.Fatal("matched outside the window")
	}

	gotID, period, ok := s.FindMatch("bn1", 125, now, 30*time.Second)
	if !ok || gotID != id || period != "30m" {
		t.Fatalf("FindMatch = %d/%q/%v, want %d/30m/true", gotID, period, ok, id)
	}

	s.SetResult(id, "win", 231.25, now)
	rec := s.List(1)[0]
	if rec.Result != "win" || rec.Payout != 231.25 || rec.SettledAt == nil {
		t.Fatalf("settled record = %+v", rec)
	}
	if _, _, ok := s.FindMatch("bn1", 125, now, 30*time.Second); ok {
		t.Fatal("a settled record must not be matched again")
	}

	// pending records stay matchable for a later update.
	id2 := s.Begin(Record{TaskID: "bn1", Account: "bn1", Amount: "50", Period: "30m"})
	s.Update(id2, func(r *Record) { r.Time = now; r.Status = StatusSuccess })
	s.SetResult(id2, "pending", 0, time.Time{})
	if got, _, ok := s.FindMatch("bn1", 50, now, 30*time.Second); !ok || got != id2 {
		t.Fatalf("pending record should remain matchable, got %d/%v", got, ok)
	}
	if rec := s.List(1)[0]; rec.SettledAt != nil {
		t.Fatalf("pending record must not carry a settledAt: %+v", rec)
	}

	// A premature loss stays matchable so a later payout can correct it to win.
	id3 := s.Begin(Record{TaskID: "bn1", Account: "bn1", Amount: "75", Period: "30m"})
	s.Update(id3, func(r *Record) { r.Time = now; r.Status = StatusSuccess })
	s.SetResult(id3, "loss", 0, now)
	got3, _, ok := s.FindMatch("bn1", 75, now, 30*time.Second)
	if !ok || got3 != id3 {
		t.Fatalf("loss record should remain matchable for correction, got %d/%v", got3, ok)
	}
	s.SetResult(got3, "win", 138.75, now)
	if rec := s.List(1)[0]; rec.Result != "win" || rec.Payout != 138.75 {
		t.Fatalf("corrected record = %+v", rec)
	}

	// A failed request never reached the exchange, so it must not be matched.
	id4 := s.Begin(Record{TaskID: "bn1", Account: "bn1", Amount: "200", Period: "30m"})
	s.Update(id4, func(r *Record) { r.Time = now; r.Status = StatusFailed })
	if _, _, ok := s.FindMatch("bn1", 200, now, 30*time.Second); ok {
		t.Fatal("failed record must not be matched")
	}
}

// Older versions could leave a settlement result on a failed record; loading
// must clear it so failed requests never show a win/loss.
func TestPersistentStoreClearsResultsOnUnsuccessfulRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.json")

	s := NewPersistentStore(10, path)
	id := s.Begin(Record{TaskID: "bn1", Account: "bn1", Amount: "125", Period: "30m"})
	now := time.Now()
	s.Update(id, func(r *Record) {
		r.Status = StatusFailed
		r.Result = "win"
		r.Payout = 231.25
		r.SettledAt = &now
	})
	s.Close()

	s2 := NewPersistentStore(10, path)
	defer s2.Close()

	rec := s2.List(1)[0]
	if rec.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if rec.Result != "" || rec.Payout != 0 || rec.SettledAt != nil {
		t.Fatalf("failed record kept a result: %+v", rec)
	}
}

func TestOpenCount(t *testing.T) {
	now := time.Now()
	s := NewStore(20)
	add := func(taskID, period string, at time.Time, status Status, result string) {
		id := s.Begin(Record{TaskID: taskID, Account: taskID, Period: period})
		s.Update(id, func(r *Record) {
			r.Time = at
			r.Status = status
			r.Result = result
		})
	}

	add("bn1", "30m", now.Add(-10*time.Minute), StatusSuccess, "")
	add("bn1", "30m", now.Add(-20*time.Minute), StatusSuccess, "pending")
	add("bn1", "30m", now.Add(-40*time.Minute), StatusSuccess, "")    // outside window
	add("bn1", "30m", now.Add(-5*time.Minute), StatusFailed, "")      // failed
	add("bn1", "30m", now.Add(-15*time.Minute), StatusSuccess, "win") // settled
	add("bn1", "15m", now.Add(-10*time.Minute), StatusSuccess, "")    // other period
	add("bn2", "30m", now.Add(-10*time.Minute), StatusSuccess, "")    // other task

	if got := s.OpenCount("bn1", "30m", now.Add(-30*time.Minute)); got != 2 {
		t.Fatalf("OpenCount = %d, want 2", got)
	}
	if got := s.OpenCount("bn2", "30m", now.Add(-30*time.Minute)); got != 1 {
		t.Fatalf("OpenCount(bn2) = %d, want 1", got)
	}
}
