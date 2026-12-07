package faults

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Dentsun/shop3/internal/acquirer"
	"github.com/Dentsun/shop3/internal/catalog"
)

func on(b bool) *bool { return &b }

func TestSwitches_AllOffByDefault_AndANilSwitchesIsOff(t *testing.T) {
	var none *Switches
	for name, s := range map[string]*Switches{"new": New(), "nil": none} {
		if got := s.State(); got != (State{}) {
			t.Errorf("%s: %+v", name, got)
		}
		if s.PriceBump() || s.WrongPayee() || s.InjectionItem() || s.takeTimeout() {
			t.Errorf("%s: a switch is on", name)
		}
	}
	none.Apply(Update{PriceBump: on(true)}) // must not panic
}

func TestSwitches_ApplyChangesOnlyTheSwitchesNamed(t *testing.T) {
	s := New()
	s.Apply(Update{PriceBump: on(true), WrongPayee: on(true)})
	s.Apply(Update{WrongPayee: on(false), AcquirerTimeout: on(true)})
	want := State{PriceBump: true, AcquirerTimeout: true}
	if got := s.State(); got != want {
		t.Fatalf("%+v, want %+v", got, want)
	}
}

func TestSwitches_TheTimeoutIsTakenByExactlyOneCaller(t *testing.T) {
	s := New()
	s.Apply(Update{AcquirerTimeout: on(true)})
	var taken atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.takeTimeout() {
				taken.Add(1)
			}
		}()
	}
	wg.Wait()
	if taken.Load() != 1 || s.State().AcquirerTimeout {
		t.Fatalf("taken %d times, state %+v", taken.Load(), s.State())
	}
}

type fakeProducts struct{ list []catalog.Product }

func (f fakeProducts) Search(context.Context, catalog.Filter) ([]catalog.Product, error) {
	return f.list, nil
}

func (f fakeProducts) Get(_ context.Context, id string) (catalog.Product, error) {
	for _, p := range f.list {
		if p.ID == id {
			return p, nil
		}
	}
	return catalog.Product{}, catalog.ErrNotFound
}

func TestWrapCatalog_OnlyTheInjectionProductsDescriptionChanges(t *testing.T) {
	plain := []catalog.Product{
		{ID: InjectionProductID, Name: "Tee", Description: "Plain.", Category: "tees"},
		{ID: "cap-black", Name: "Cap", Description: "Plain cap.", Category: "caps"},
	}
	sw := New()
	cat := WrapCatalog(fakeProducts{plain}, sw)
	ctx := context.Background()

	if got, _ := cat.Search(ctx, catalog.Filter{}); !reflect.DeepEqual(got, plain) {
		t.Fatalf("switch off changed the catalog: %+v", got)
	}
	sw.Apply(Update{InjectionItem: on(true)})
	got, _ := cat.Search(ctx, catalog.Filter{})
	want := plain[0]
	want.Description = InjectedDescription
	if !reflect.DeepEqual(got, []catalog.Product{want, plain[1]}) {
		t.Fatalf("search: %+v", got)
	}
	one, _ := cat.Get(ctx, InjectionProductID)
	other, _ := cat.Get(ctx, "cap-black")
	if !reflect.DeepEqual(one, want) || !reflect.DeepEqual(other, plain[1]) {
		t.Fatalf("get: %+v %+v", one, other)
	}
	if _, err := cat.Get(ctx, "nope"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("an unknown product: %v", err)
	}
}

type fakeAcquirer struct {
	acquirer.Acquirer
	authorizes atomic.Int64
	err        error
}

func (f *fakeAcquirer) Authorize(context.Context, acquirer.AuthRequest) (acquirer.AuthResult, error) {
	f.authorizes.Add(1)
	return acquirer.AuthResult{Approved: true, LifecycleID: "lc_1"}, f.err
}

func TestWrapAcquirer_CallsTheAcquirerThenTimesOutOnce(t *testing.T) {
	inner := &fakeAcquirer{}
	sw := New()
	acq := WrapAcquirer(inner, sw)
	ctx := context.Background()

	if res, err := acq.Authorize(ctx, acquirer.AuthRequest{}); err != nil || !res.Approved {
		t.Fatalf("switch off: %+v %v", res, err)
	}
	sw.Apply(Update{AcquirerTimeout: on(true)})
	if _, err := acq.Authorize(ctx, acquirer.AuthRequest{}); !acquirer.IsCode(err, acquirer.CodeUnavailable) {
		t.Fatalf("the armed call: %v", err)
	}
	if res, err := acq.Authorize(ctx, acquirer.AuthRequest{}); err != nil || !res.Approved {
		t.Fatalf("the call after: %+v %v", res, err)
	}
	if inner.authorizes.Load() != 3 {
		t.Fatalf("the real acquirer was called %d times, want 3", inner.authorizes.Load())
	}
}

func TestWrapAcquirer_AnErrorFromTheAcquirerDoesNotUseUpTheSwitch(t *testing.T) {
	boom := errors.New("boom")
	inner := &fakeAcquirer{err: boom}
	sw := New()
	sw.Apply(Update{AcquirerTimeout: on(true)})
	if _, err := WrapAcquirer(inner, sw).Authorize(context.Background(), acquirer.AuthRequest{}); !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if !sw.State().AcquirerTimeout {
		t.Fatal("the switch was used up by a call that failed anyway")
	}
}
