// Package notify renders reservation event emails from embedded templates and
// delivers queued outbox rows through a Mailer (SMTP or log-only).
package notify

import (
	"bytes"
	"embed"
	"fmt"
	htmltpl "html/template"
	"strings"
	texttpl "text/template"

	"github.com/kcloutier/haunt/internal/domain"
)

// Event names the five v1 notification events (build plan, Email
// notifications). The string values match email_outbox.event.
type Event string

const (
	EventRequested        Event = "reservation.requested"
	EventApproved         Event = "reservation.approved"
	EventRejected         Event = "reservation.rejected"
	EventCancelledByAdmin Event = "reservation.cancelled_by_admin"
	EventOverlappedForce  Event = "reservation.overlapped_force"
)

// Data carries everything the event templates may reference. Unused fields
// per event are left zero; each template reads only what it needs.
type Data struct {
	// Recipient is the person this message goes to (the owner for decision
	// notices, an admin for requested).
	RecipientName  string
	RecipientEmail string
	// Actor is the person whose action triggered the event (the requester, or
	// the admin who approved/rejected/cancelled).
	ActorName  string
	ActorEmail string
	// Range is the reservation the notice is about.
	Range domain.DateRange
	// Reason is an optional rejection explanation; Note is the requester's
	// free text shown to admins.
	Reason string
	Note   string
	// Forced marks a force approval; Blocked lists the overlapping ranges to
	// name (others' reservations for approved, the recipient's own for
	// overlapped_force).
	Forced  bool
	Blocked []domain.DateRange
	// AppURL is the absolute link to the app page for this notice: the admin
	// queue for requested, "My reservations" for guest notices. Empty renders
	// no link (e.g. a command with no configured public URL).
	AppURL string
}

//go:embed templates/*/*.tmpl
var templateFS embed.FS

// funcMap is shared by the text and HTML template sets.
var funcMap = map[string]any{
	// who renders "Name <email>" when a display name exists and differs from
	// the address, else just the address.
	"who": func(name, email string) string {
		if name != "" && name != email {
			return fmt.Sprintf("%s <%s>", name, email)
		}
		return email
	},
}

// parsed holds the per-event template triples, built once at init.
type parsed struct {
	subject  *texttpl.Template
	bodyText *texttpl.Template
	bodyHTML *htmltpl.Template
}

var templates map[Event]parsed

func init() {
	events := []Event{EventRequested, EventApproved, EventRejected, EventCancelledByAdmin, EventOverlappedForce}
	templates = make(map[Event]parsed, len(events))
	for _, ev := range events {
		dir := "templates/" + string(ev)
		templates[ev] = parsed{
			subject:  mustParseText(dir, "subject.tmpl"),
			bodyText: mustParseText(dir, "body.txt.tmpl"),
			bodyHTML: mustParseHTML(dir, "body.html.tmpl"),
		}
	}
}

// mustParseText parses one embedded file into a text/template. ParseFS names
// templates by the base name of the file, so the parsed template is retrieved
// with Lookup; the root receiver stays empty.
func mustParseText(dir, name string) *texttpl.Template {
	set := texttpl.Must(texttpl.New("root").Funcs(funcMap).ParseFS(templateFS, dir+"/"+name))
	return set.Lookup(name)
}

// mustParseHTML is mustParseText for the HTML alternative part.
func mustParseHTML(dir, name string) *htmltpl.Template {
	set := htmltpl.Must(htmltpl.New("root").Funcs(funcMap).ParseFS(templateFS, dir+"/"+name))
	return set.Lookup(name)
}

// Render snapshots an event notice at enqueue time: subject, plain-text body,
// and a minimal HTML alternative. A later template change never rewrites
// history because the service stores these strings in the outbox row.
func Render(event Event, d Data) (subject, bodyText, bodyHTML string, err error) {
	tpl, ok := templates[event]
	if !ok {
		return "", "", "", fmt.Errorf("unknown notification event %q", event)
	}
	if subject, err = execText(tpl.subject, d); err != nil {
		return "", "", "", fmt.Errorf("render %s subject: %w", event, err)
	}
	if bodyText, err = execText(tpl.bodyText, d); err != nil {
		return "", "", "", fmt.Errorf("render %s text body: %w", event, err)
	}
	if bodyHTML, err = execText(tpl.bodyHTML, d); err != nil {
		return "", "", "", fmt.Errorf("render %s html body: %w", event, err)
	}
	return subject, bodyText, bodyHTML, nil
}

func execText(tpl any, d Data) (string, error) {
	var buf bytes.Buffer
	switch t := tpl.(type) {
	case *texttpl.Template:
		if err := t.Execute(&buf, d); err != nil {
			return "", err
		}
	case *htmltpl.Template:
		if err := t.Execute(&buf, d); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported template type %T", tpl)
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}
