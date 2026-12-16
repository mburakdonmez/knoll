package entrance

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// denStore records the calls of the dispatcher.
type denStore struct {
	created model.EntranceRequest
	ids     []string
}

func (s *denStore) List(context.Context, Filter) model.EntranceList {
	return model.EntranceList{Entrances: []model.Entrance{{Ref: "n:n1:be_1", Kind: model.EntranceDen, Protocol: model.PortProtocolTCP}},
		Errors: []model.EntranceListError{{Where: "n2"}}}
}
func (s *denStore) Create(_ context.Context, req model.EntranceRequest) (model.Entrance, error) {
	s.created = req
	return model.Entrance{Kind: model.EntranceDen}, nil
}
func (s *denStore) Get(_ context.Context, id string) (model.Entrance, error) {
	s.ids = append(s.ids, "get "+id)
	return model.Entrance{}, nil
}
func (s *denStore) Update(_ context.Context, id string, _ model.EntrancePatch) (model.Entrance, error) {
	s.ids = append(s.ids, "update "+id)
	return model.Entrance{}, nil
}
func (s *denStore) Remove(_ context.Context, id string) error {
	s.ids = append(s.ids, "remove "+id)
	return nil
}

func status(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func TestDispatcherDen(t *testing.T) {
	ctx := context.Background()
	s := &denStore{}
	d := &Dispatcher{Den: s}
	req := model.EntranceRequest{Kind: model.EntranceDen, Node: "p:t:n1", Den: "a", RemotePort: 5432, ListenDen: "b"}
	if _, err := d.Create(ctx, req); err != nil {
		t.Fatal(err)
	}
	if c := s.created; c.ListenNode != "p:t:n1" || c.Bind != model.DefaultForwardBind || c.Mode != model.ForwardEphemeral || c.Protocol != model.PortProtocolTCP {
		t.Fatalf("defaults: %+v", c)
	}
	for _, bad := range []model.EntranceRequest{
		{Kind: model.EntranceDen, Node: "n1", Den: "a", RemotePort: 1},
		{Kind: model.EntranceDen, Node: "n1", Den: "a", RemotePort: 1, ListenDen: "b", Name: "x"},
		{Kind: model.EntranceDen, Node: "n1", Den: "a", RemotePort: 1, ListenDen: "b", OwnerPID: 7},
		{Kind: model.EntranceDen, Node: "n1", Den: "a", RemotePort: 1, ListenDen: "b", IdleTimeoutSec: 86401},
	} {
		if _, err := d.Create(ctx, bad); status(err) != http.StatusBadRequest {
			t.Errorf("create %+v: %v", bad, err)
		}
	}

	if _, err := d.Get(ctx, "n:p:t:n1:be_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Update(ctx, "n:n1:be_2", model.EntrancePatch{}); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(ctx, "n:n1:be_3"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"get p:t:n1:be_1", "update n1:be_2", "remove n1:be_3"}; len(s.ids) != 3 || s.ids[0] != want[0] || s.ids[1] != want[1] || s.ids[2] != want[2] {
		t.Fatalf("calls %v, want %v", s.ids, want)
	}
	if _, err := d.Update(ctx, "n:n1:be_2", model.EntrancePatch{Route: &model.RouteOptions{}}); status(err) != http.StatusBadRequest {
		t.Fatalf("route patch: %v", err)
	}
	for _, ref := range []string{"n:be_1", "n:n1:", "n::"} {
		if _, err := d.Get(ctx, ref); status(err) != http.StatusBadRequest {
			t.Errorf("get %q: %v", ref, err)
		}
	}

	l := d.List(ctx, Filter{})
	if len(l.Entrances) != 1 || len(l.Errors) != 1 {
		t.Fatalf("list: %+v", l)
	}
	if l := d.List(ctx, Filter{Kind: model.EntranceMachine}); len(l.Entrances) != 0 || len(l.Errors) != 0 {
		t.Fatalf("list machine: %+v", l)
	}

	none := &Dispatcher{}
	if _, err := none.Create(ctx, req); status(err) != http.StatusBadRequest {
		t.Fatalf("no den store: %v", err)
	}
	if err := none.Remove(ctx, "n:n1:be_1"); status(err) != http.StatusBadRequest {
		t.Fatalf("no den store remove: %v", err)
	}
}

func TestFilterListenDen(t *testing.T) {
	list := []model.Entrance{
		{Kind: model.EntranceDen, ListenDen: "a"},
		{Kind: model.EntranceDen, ListenDen: "b"},
		{Kind: model.EntranceMachine},
	}
	f := FilterFromQuery(url.Values{"listen_den": {"a"}})
	if got := f.Apply(list); len(got) != 1 || got[0].ListenDen != "a" {
		t.Fatalf("apply: %+v", got)
	}
	if f.WantsKind(model.EntranceMachine) || f.WantsKind(model.EntranceRoute) || !f.WantsKind(model.EntranceDen) {
		t.Fatal("listen_den must keep only kind den")
	}
	if got := (Filter{}).Apply(list); len(got) != 3 {
		t.Fatalf("empty filter: %+v", got)
	}
}
