package notify_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/notify"
)

var update = flag.Bool("update", false, "rewrite golden files under testdata")

// goldenData pins one representative payload per event. The golden files are
// the contract: template edits that change wording must update them
// deliberately with `go test ./internal/notify -update`.
func goldenData(event notify.Event) notify.Data {
	stay := domain.DateRange{Start: "2027-01-10", End: "2027-01-12"}
	switch event {
	case notify.EventRequested:
		return notify.Data{
			RecipientName:  "Ada Lovelace",
			RecipientEmail: "ada@example.com",
			ActorName:      "Grace Hopper",
			ActorEmail:     "grace@example.com",
			Range:          stay,
			Note:           "Quiet weekend, arriving late.",
		}
	case notify.EventApproved:
		return notify.Data{
			RecipientName:  "Grace Hopper",
			RecipientEmail: "grace@example.com",
			ActorName:      "Ada Lovelace",
			ActorEmail:     "ada@example.com",
			Range:          stay,
		}
	case notify.EventRejected:
		return notify.Data{
			RecipientName:  "Grace Hopper",
			RecipientEmail: "grace@example.com",
			ActorName:      "Ada Lovelace",
			ActorEmail:     "ada@example.com",
			Range:          stay,
			Reason:         "Cottage maintenance that week.",
		}
	case notify.EventCancelledByAdmin:
		return notify.Data{
			RecipientName:  "Grace Hopper",
			RecipientEmail: "grace@example.com",
			ActorName:      "Ada Lovelace",
			ActorEmail:     "ada@example.com",
			Range:          stay,
		}
	case notify.EventOverlappedForce:
		return notify.Data{
			RecipientName:  "Grace Hopper",
			RecipientEmail: "grace@example.com",
			ActorName:      "Ada Lovelace",
			ActorEmail:     "ada@example.com",
			Range:          domain.DateRange{Start: "2027-01-11", End: "2027-01-15"},
			Blocked: []domain.DateRange{
				{Start: "2027-01-10", End: "2027-01-12"},
				{Start: "2027-01-14", End: "2027-01-16"},
			},
		}
	}
	panic("unknown event " + string(event))
}

func TestRenderGolden(t *testing.T) {
	events := []notify.Event{
		notify.EventRequested,
		notify.EventApproved,
		notify.EventRejected,
		notify.EventCancelledByAdmin,
		notify.EventOverlappedForce,
	}
	for _, ev := range events {
		t.Run(string(ev), func(t *testing.T) {
			subject, text, html, err := notify.Render(ev, goldenData(ev))
			if err != nil {
				t.Fatalf("Render(%s): %v", ev, err)
			}
			checkGolden(t, string(ev)+".subject.txt", subject)
			checkGolden(t, string(ev)+".body.txt", text)
			checkGolden(t, string(ev)+".body.html", html)
		})
	}
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create testdata dir: %v", err)
		}
		if err := os.WriteFile(path, []byte(got+"\n"), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run: go test ./internal/notify -update)", name, err)
	}
	if got != strings.TrimSuffix(string(want), "\n") {
		t.Errorf("%s mismatch:\n--- got ---\n%s\n--- want ---\n%s", name, got, strings.TrimSuffix(string(want), "\n"))
	}
}

// TestRenderBranches covers template branches the goldens do not: a force
// approval listing blocked ranges, and optional fields left empty.
func TestRenderBranches(t *testing.T) {
	stay := domain.DateRange{Start: "2027-01-10", End: "2027-01-12"}

	_, text, _, err := notify.Render(notify.EventApproved, notify.Data{
		RecipientEmail: "grace@example.com",
		Range:          stay,
		Forced:         true,
		Blocked:        []domain.DateRange{{Start: "2027-01-08", End: "2027-01-11"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"force-approved", "2027-01-08 to 2027-01-11"} {
		if !strings.Contains(text, want) {
			t.Errorf("forced approval body missing %q:\n%s", want, text)
		}
	}

	subject, text, _, err := notify.Render(notify.EventRequested, notify.Data{
		ActorName: "Grace Hopper", ActorEmail: "grace@example.com", Range: stay,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "2027-01-10 to 2027-01-12") {
		t.Errorf("subject missing dates: %q", subject)
	}
	if strings.Contains(text, "Note:") {
		t.Errorf("empty note should render no Note line:\n%s", text)
	}

	_, text, _, err = notify.Render(notify.EventRejected, notify.Data{
		RecipientEmail: "grace@example.com", Range: stay,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "Reason:") {
		t.Errorf("empty reason should render no Reason line:\n%s", text)
	}

	// "who" collapses to the bare address when no display name exists.
	_, text, _, err = notify.Render(notify.EventRequested, notify.Data{
		ActorEmail: "grace@example.com", Range: stay,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "grace@example.com requested ") {
		t.Errorf("who should render bare address, got:\n%s", text)
	}
}

// TestRenderHTMLEscapes guards the HTML alternative against injection through
// user-controlled fields (notes, names).
func TestRenderHTMLEscapes(t *testing.T) {
	_, _, html, err := notify.Render(notify.EventRequested, notify.Data{
		ActorName:  "<script>evil</script>",
		ActorEmail: "e@x.example",
		Range:      domain.DateRange{Start: "2027-01-10", End: "2027-01-12"},
		Note:       "<b>bold</b>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, "<b>bold</b>") {
		t.Errorf("HTML body not escaped:\n%s", html)
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Errorf("HTML body missing escaped name:\n%s", html)
	}
}

func TestRenderUnknownEvent(t *testing.T) {
	if _, _, _, err := notify.Render("reservation.made_up", notify.Data{}); err == nil {
		t.Fatal("unknown event should error")
	}
}
