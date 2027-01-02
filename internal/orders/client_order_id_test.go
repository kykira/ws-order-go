package orders

import "testing"

func TestFindByClientOrderID(t *testing.T) {
	s := NewStore(10)
	id1 := s.Begin(Record{TaskID: "t1", Amount: "2"})
	id2 := s.Begin(Record{TaskID: "t1", Amount: "2"})
	s.Update(id1, func(r *Record) { r.Status = StatusSuccess; r.ClientOrderID = "cid-1" })
	s.Update(id2, func(r *Record) { r.Status = StatusSuccess; r.ClientOrderID = "cid-2" })

	if got, ok := s.FindByClientOrderID("t1", "cid-2"); !ok || got != id2 {
		t.Fatalf("FindByClientOrderID(cid-2) = (%d,%v), want (%d,true)", got, ok, id2)
	}
	if _, ok := s.FindByClientOrderID("t2", "cid-1"); ok {
		t.Fatalf("must not match another task's clientOrderId")
	}
	if _, ok := s.FindByClientOrderID("t1", ""); ok {
		t.Fatalf("empty clientOrderId must not match")
	}
	// Failed attempts are never settlement candidates.
	id3 := s.Begin(Record{TaskID: "t1", Amount: "2"})
	s.Update(id3, func(r *Record) { r.Status = StatusFailed; r.ClientOrderID = "cid-3" })
	if _, ok := s.FindByClientOrderID("t1", "cid-3"); ok {
		t.Fatalf("failed record must not match")
	}
}
