package board_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

type template struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Labels      []label `json:"labels"`
}

func templatesPath(b board) string { return "/api/coreban/boards/" + b.ID + "/templates" }

func labelNamesOf(ls []label) []string {
	out := []string{}
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return out
}

func TestATemplateIsMadeEditedAndDeletedWithItsLabels(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Quests")
	pg, urgent := o.addLabel(b, "P&G"), o.addLabel(b, "URGENT")

	rec := o.do(http.MethodPost, templatesPath(b), map[string]any{
		"name": "  P&G email ", "title": "[P&G] ", "description": "- [ ] draft\n- [ ] send",
		"label_ids": []string{pg.ID, pg.ID},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body %s", rec.Code, rec.Body)
	}
	tp := decode[template](t, rec)
	if tp.Name != "P&G email" || tp.Title != "[P&G] " || tp.Description != "- [ ] draft\n- [ ] send" ||
		!slices.Equal(labelNamesOf(tp.Labels), []string{"P&G"}) {
		t.Errorf("created = %+v", tp)
	}
	o.do(http.MethodPost, templatesPath(b), map[string]any{"name": "Errand"})

	list := decode[[]template](t, o.do(http.MethodGet, templatesPath(b), nil))
	if len(list) != 2 || list[0].Name != "Errand" || list[1].Name != "P&G email" || list[0].Labels == nil {
		t.Fatalf("list = %+v, want Errand then P&G email by name", list)
	}

	// An edit changes only what it sends; label_ids replaces the labels.
	path := templatesPath(b) + "/" + tp.ID
	rec = o.do(http.MethodPatch, path, map[string]any{"label_ids": []string{urgent.ID, pg.ID}})
	got := decode[template](t, rec)
	if rec.Code != http.StatusOK || got.Title != "[P&G] " || !slices.Equal(labelNamesOf(got.Labels), []string{"P&G", "URGENT"}) {
		t.Fatalf("relabel: status = %d, body %s", rec.Code, rec.Body)
	}
	// Deleting a label takes it off the template.
	o.do(http.MethodDelete, labelsPath(b)+"/"+urgent.ID, nil)
	got = decode[template](t, o.do(http.MethodPatch, path, map[string]any{"title": "P&G: "}))
	if got.Title != "P&G: " || !slices.Equal(labelNamesOf(got.Labels), []string{"P&G"}) {
		t.Errorf("after label delete = %+v", got)
	}

	if rec := o.do(http.MethodDelete, path, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body %s", rec.Code, rec.Body)
	}
	refusal(t, o.do(http.MethodDelete, path, nil), http.StatusNotFound, "template not found")
}

func TestATemplateTakesOnlyItsBoardsLabelsAndANamedBody(t *testing.T) {
	o, _ := newOwner(t)
	b, other := o.create("Quests"), o.create("Home")
	theirs := o.addLabel(other, "Chores")

	refusal(t, o.do(http.MethodPost, templatesPath(b), map[string]any{"title": "x"}), http.StatusBadRequest, "name is required")
	refusal(t, o.do(http.MethodPost, templatesPath(b), map[string]any{"name": " "}), http.StatusBadRequest, "name is required")
	refusal(t, o.do(http.MethodPost, templatesPath(b), map[string]any{"name": "x", "label_ids": []string{theirs.ID}}),
		http.StatusBadRequest, "label_ids holds a label that is not on this board")
	refusal(t, o.do(http.MethodPost, templatesPath(b), map[string]any{"name": "x", "label_ids": []string{"nope"}}),
		http.StatusBadRequest, "label_ids holds an id that is not a UUID")
	if list := decode[[]template](t, o.do(http.MethodGet, templatesPath(b), nil)); len(list) != 0 {
		t.Errorf("a refused create left %+v", list)
	}
}

func TestTemplatesArePrivateAndOfflineWritesApplyByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	stranger, _ := newOwner(t)
	b := o.create("Quests")
	id := uuid.NewString()
	now := time.Now().UTC()
	body := map[string]any{"id": id, "name": "Errand", "edited_at": now.Format(time.RFC3339Nano)}
	if rec := o.do(http.MethodPost, templatesPath(b), body); rec.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body %s", rec.Code, rec.Body)
	}
	// A resend comes back as it is.
	if rec := o.do(http.MethodPost, templatesPath(b), body); rec.Code != http.StatusOK {
		t.Fatalf("resend: status = %d, body %s", rec.Code, rec.Body)
	}
	// An older edit loses to the newer one already there.
	path := templatesPath(b) + "/" + id
	o.do(http.MethodPatch, path, map[string]any{"name": "Newer", "edited_at": now.Add(time.Minute).Format(time.RFC3339Nano)})
	got := decode[template](t, o.do(http.MethodPatch, path, map[string]any{"name": "Older", "edited_at": now.Format(time.RFC3339Nano)}))
	if got.Name != "Newer" {
		t.Errorf("name = %q, want the newer edit", got.Name)
	}

	refusal(t, stranger.do(http.MethodGet, templatesPath(b), nil), http.StatusNotFound, "board not found")
	refusal(t, stranger.do(http.MethodPatch, path, map[string]any{"name": "mine"}), http.StatusNotFound, "board not found")
	theirs := stranger.create("Theirs")
	refusal(t, stranger.do(http.MethodPost, templatesPath(theirs), map[string]any{"id": id, "name": "x"}),
		http.StatusConflict, "that id is already in use")
}
