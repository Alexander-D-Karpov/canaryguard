package e2e

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
)

func resultMessage(status v1.RunStatus, revision int32) *v1.WatchRunResponse {
	return &v1.WatchRunResponse{Update: &v1.WatchRunResponse_Finished{
		Finished: &v1.Run{Status: status, Revision: revision},
	}}
}

func eventMessage(position int64, event *v1.Event) *v1.WatchRunResponse {
	event.Time = timestamppb.Now()
	return &v1.WatchRunResponse{Update: &v1.WatchRunResponse_Event{
		Event: &v1.StoredEvent{Position: position, Event: event},
	}}
}

func TestCheckoutWaitsForAllDeliveries(t *testing.T) {
	for _, order := range []string{"RFE", "REF", "FER", "FRE", "ERF", "EFR"} {
		t.Run(order, func(t *testing.T) {
			r := new(record)
			pos := int64(0)
			send := func(e *v1.Event) {
				pos += 3
				r.take(eventMessage(pos, e))
			}
			step := func(n int) {
				send(&v1.Event{Id: fmt.Sprintf("sdk-%d", n), Kind: &v1.Event_StepPass{StepPass: &v1.StepPass{Step: fmt.Sprint(n)}}})
			}
			for i := 1; i < 15; i++ {
				send(&v1.Event{Id: fmt.Sprintf("sdk-%d", i), Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: "hello"}}})
			}
			step(15)
			r.take(resultMessage(lost, 3))
			during := r.snapshot()
			for i, kind := range order {
				switch kind {
				case 'R':
					r.take(resultMessage(passed, 4))
					r.take(resultMessage(lost, 3))
				case 'F':
					send(&v1.Event{Id: "file-receipt", Kind: &v1.Event_FileAttached{FileAttached: &v1.FileAttached{Name: "receipt.json"}}})
				case 'E':
					for n := 16; n <= 21; n++ {
						step(n)
					}
					// Номер 22 зарезервирован для файла, у которого свой канал доставки.
					if r.snapshot().checkoutReady() {
						t.Fatal("seven steps without scenario completion are not enough")
					}
					send(&v1.Event{Id: "sdk-23", Kind: &v1.Event_ScenarioComplete{ScenarioComplete: &v1.ScenarioComplete{Scenario: "Checkout"}}})
				}
				got := r.snapshot()
				if got.checkoutReady() != (i == len(order)-1) {
					t.Fatalf("unexpected readiness after %s", order[:i+1])
				}
				if i < len(order)-1 && got.checkCheckout() == nil {
					t.Fatalf("incomplete delivery accepted after %s", order[:i+1])
				}
			}
			got := r.snapshot()
			if during.passed != 1 || !slices.Equal(during.statuses(), []v1.RunStatus{lost}) || !slices.Equal(got.statuses(), []v1.RunStatus{lost, passed}) {
				t.Fatalf("status before reconnect %v, after %v", during.statuses(), got.statuses())
			}
			if err := got.checkCheckout(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCheckoutRejectsBadTelemetry(t *testing.T) {
	good := trace{
		results: []*v1.Run{{Status: passed, Revision: 3}},
		passed:  7, ends: 1, files: 1,
		ids: []string{"sdk-1", "sdk-2", "sdk-3", "sdk-4", "sdk-5", "sdk-6", "sdk-7", "file-receipt", "sdk-9"},
	}
	if err := good.checkCheckout(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*trace){
		"missing event":        func(s *trace) { s.ids = slices.Delete(s.ids, 2, 3) },
		"duplicate id":         func(s *trace) { s.ids[1] = s.ids[0] },
		"position replay":      func(s *trace) { s.repeats++ },
		"wrong order":          func(s *trace) { s.ids[1], s.ids[2] = s.ids[2], s.ids[1] },
		"missing step":         func(s *trace) { s.passed-- },
		"failed step":          func(s *trace) { s.failed++ },
		"duplicate file":       func(s *trace) { s.files++ },
		"duplicate completion": func(s *trace) { s.ends++ },
		"missing completion":   func(s *trace) { s.ends-- },
		"wrong status":         func(s *trace) { s.results = []*v1.Run{{Status: lost}} },
	} {
		t.Run(name, func(t *testing.T) {
			s := good
			s.ids = slices.Clone(good.ids)
			mutate(&s)
			if s.checkCheckout() == nil {
				t.Fatal("corrupt delivery accepted")
			}
		})
	}
}

func TestSnapshotDuringDelivery(t *testing.T) {
	r := new(record)
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 1; i <= 200; i++ {
			r.take(eventMessage(int64(3*i), &v1.Event{Id: fmt.Sprintf("x-%d", i), Kind: &v1.Event_LogChunk{LogChunk: &v1.LogChunk{Text: "log"}}}))
		}
	})
	for range 100 {
		got := r.snapshot()
		if len(got.ids) != got.lines {
			t.Fatalf("inconsistent event count %d, lines %d", len(got.ids), got.lines)
		}
	}
	wg.Wait()
	got := r.snapshot()
	if err := got.complete(); err != nil || len(got.ids) != 200 {
		t.Fatalf("got %d events, error %v", len(got.ids), err)
	}
}
