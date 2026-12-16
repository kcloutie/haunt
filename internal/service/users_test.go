package service_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// countSessions is the live session-row count for a user.
func countSessions(t *testing.T, s *store.Store, userID int64) int {
	t.Helper()
	n, err := s.CountSessionsByUser(t.Context(), userID)
	if err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return n
}

// issueSession plants a session row for userID and returns its token hash.
func issueSession(t *testing.T, s *store.Store, userID int64) string {
	t.Helper()
	sum := sha256.Sum256([]byte(fmt.Sprintf("token-for-%d", userID)))
	hash := hex.EncodeToString(sum[:])
	if err := s.CreateSession(t.Context(), hash, userID, fixedClock().Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return hash
}

func TestSetRoleUserToAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	target := createUser(t, s, "target@h.test", "user")
	svc := newSvc(t, s, nil)

	u, err := svc.SetRole(ctx, admin, target, "admin")
	if err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	if u.Role != "admin" {
		t.Fatalf("role = %q, want admin", u.Role)
	}
	if n := countAudit(t, s, "user.role_change", admin); n != 1 {
		t.Fatalf("role-change audit rows = %d, want 1", n)
	}
	details := auditDetails(t, s, "user.role_change")
	if details["from"] != "user" || details["to"] != "admin" {
		t.Fatalf("audit details = %v, want from=user to=admin", details)
	}
}

func TestSetRoleRequiresAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	userA := createUser(t, s, "a@h.test", "user")
	userB := createUser(t, s, "b@h.test", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, userA, userB, "admin"); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("SetRole as non-admin err = %v, want ErrNotAdmin", err)
	}
}

// TestSetRoleRejectsDisabledAdmin: a disabled admin has no powers.
func TestSetRoleRejectsDisabledAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	target := createUser(t, s, "target@h.test", "user")
	if err := s.SetUserDisabled(ctx, admin, true); err != nil {
		t.Fatalf("SetUserDisabled: %v", err)
	}
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, admin, target, "admin"); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("SetRole as disabled admin err = %v, want ErrNotAdmin", err)
	}
}

func TestSetRoleRejectsUnknownRole(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	target := createUser(t, s, "target@h.test", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, admin, target, "root"); !errors.Is(err, service.ErrInvalidRole) {
		t.Fatalf("SetRole root err = %v, want ErrInvalidRole", err)
	}
}

func TestSetRoleUnknownTarget(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, admin, 9999, "admin"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SetRole unknown target err = %v, want ErrNotFound", err)
	}
}

// TestDemoteLastAdminBlocked is the lockout guard: demoting the only admin
// would leave nobody who can manage roles.
func TestDemoteLastAdminBlocked(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, admin, admin, "user"); !errors.Is(err, service.ErrLastAdmin) {
		t.Fatalf("demote sole admin err = %v, want ErrLastAdmin", err)
	}
	u, err := s.GetUser(ctx, admin)
	if err != nil || u.Role != "admin" {
		t.Fatalf("sole admin demoted anyway: role=%q err=%v", u.Role, err)
	}
}

// TestDemoteWithSecondAdminAllowed shows the guard only trips on the last one.
func TestDemoteWithSecondAdminAllowed(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	adminA := createUser(t, s, "a@h.test", "admin")
	adminB := createUser(t, s, "b@h.test", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetRole(ctx, adminA, adminB, "user"); err != nil {
		t.Fatalf("demote one of two admins: %v", err)
	}
	u, _ := s.GetUser(ctx, adminB)
	if u.Role != "user" {
		t.Fatalf("role = %q, want user", u.Role)
	}
}

// TestDemoteConfigAdminRefused: config-listed admins are managed by config,
// so the service refuses to demote them (build plan, Product Rule 6).
func TestDemoteConfigAdminRefused(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	adminA := createUser(t, s, "a@h.test", "admin")
	cfgAdmin := createUser(t, s, "Cfg@H.test", "admin") // mixed case: config matches case-insensitively
	svc := newSvc(t, s, []string{"cfg@h.test"})

	if _, err := svc.SetRole(ctx, adminA, cfgAdmin, "user"); !errors.Is(err, service.ErrConfigManaged) {
		t.Fatalf("demote config admin err = %v, want ErrConfigManaged", err)
	}
	u, _ := s.GetUser(ctx, cfgAdmin)
	if u.Role != "admin" {
		t.Fatalf("config admin demoted anyway: role = %q", u.Role)
	}
}

// TestPromoteConfigAdminAllowed: the config guard only blocks demotion;
// promoting a config-listed user is a plain no-op-or-promote.
func TestPromoteConfigAdminAllowed(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	adminA := createUser(t, s, "a@h.test", "admin")
	cfgUser := createUser(t, s, "cfg@h.test", "user")
	svc := newSvc(t, s, []string{"cfg@h.test"})

	u, err := svc.SetRole(ctx, adminA, cfgUser, "admin")
	if err != nil {
		t.Fatalf("promote config user: %v", err)
	}
	if u.Role != "admin" {
		t.Fatalf("role = %q, want admin", u.Role)
	}
}

// TestSetDisabledRevokesSessions is plan rule 5: disabling an account
// deletes its active sessions in the same transaction.
func TestSetDisabledRevokesSessions(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	target := createUser(t, s, "target@h.test", "user")
	svc := newSvc(t, s, nil)

	hash := issueSession(t, s, target)
	if n := countSessions(t, s, target); n != 1 {
		t.Fatalf("sessions before disable = %d, want 1", n)
	}

	u, err := svc.SetDisabled(ctx, admin, target, true)
	if err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if !u.Disabled {
		t.Fatal("target not marked disabled")
	}
	if n := countSessions(t, s, target); n != 0 {
		t.Fatalf("sessions after disable = %d, want 0", n)
	}
	if _, _, err := s.GetSessionUser(ctx, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetSessionUser err = %v, want ErrNotFound", err)
	}
	if n := countAudit(t, s, "user.disabled", admin); n != 1 {
		t.Fatalf("disabled audit rows = %d, want 1", n)
	}
}

// TestEnableDoesNotRestoreSessions: re-enabling does not resurrect revoked
// sessions (plan rule 5).
func TestEnableDoesNotRestoreSessions(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "admin@h.test", "admin")
	target := createUser(t, s, "target@h.test", "user")
	svc := newSvc(t, s, nil)

	hash := issueSession(t, s, target)
	if _, err := svc.SetDisabled(ctx, admin, target, true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := svc.SetDisabled(ctx, admin, target, false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	u, _ := s.GetUser(ctx, target)
	if u.Disabled {
		t.Fatal("target still disabled after enable")
	}
	if _, _, err := s.GetSessionUser(ctx, hash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoked session survived re-enable: err = %v", err)
	}
	if n := countAudit(t, s, "user.enabled", admin); n != 1 {
		t.Fatalf("enabled audit rows = %d, want 1", n)
	}
}

func TestSetDisabledRequiresAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	userA := createUser(t, s, "a@h.test", "user")
	userB := createUser(t, s, "b@h.test", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetDisabled(ctx, userA, userB, true); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("SetDisabled as non-admin err = %v, want ErrNotAdmin", err)
	}
}

// countAuditBySystem counts audit rows with a NULL actor (CLI/system).
func countAuditBySystem(t *testing.T, s *store.Store, action string) int {
	t.Helper()
	var n int
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log WHERE action = ? AND actor_id IS NULL`, action).Scan(&n)
	if err != nil {
		t.Fatalf("count system audit: %v", err)
	}
	return n
}

// TestPromoteByEmailCreatesUser: the CLI promote path creates absent users
// and grants admin, audited with a NULL actor (build plan, CLI section).
func TestPromoteByEmailCreatesUser(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "admin@h.test", "admin") // keep a second admin around
	svc := newSvc(t, s, nil)

	u, err := svc.PromoteByEmail(ctx, "New@H.test")
	if err != nil {
		t.Fatalf("PromoteByEmail: %v", err)
	}
	if u.Email != "new@h.test" || u.Role != "admin" {
		t.Fatalf("user = %s/%s, want new@h.test/admin", u.Email, u.Role)
	}
	if n := countAuditBySystem(t, s, "user.role_change"); n != 1 {
		t.Fatalf("system role-change rows = %d, want 1", n)
	}
	details := auditDetails(t, s, "user.role_change")
	if details["from"] != "user" || details["to"] != "admin" {
		t.Fatalf("audit details = %v, want from=user to=admin", details)
	}
}

// TestPromoteByEmailIdempotent: promoting an existing admin is a no-op.
func TestPromoteByEmailIdempotent(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "admin@h.test", "admin")
	svc := newSvc(t, s, nil)

	u, err := svc.PromoteByEmail(ctx, "admin@h.test")
	if err != nil {
		t.Fatalf("PromoteByEmail: %v", err)
	}
	if u.Role != "admin" {
		t.Fatalf("role = %q, want admin", u.Role)
	}
	if n := countAuditBySystem(t, s, "user.role_change"); n != 0 {
		t.Fatalf("system role-change rows = %d, want 0", n)
	}
}

// TestDemoteByEmailUnknown: demoting an unknown email is ErrNotFound.
func TestDemoteByEmailUnknown(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "admin@h.test", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.DemoteByEmail(ctx, "ghost@h.test"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DemoteByEmail unknown err = %v, want ErrNotFound", err)
	}
}

// TestDemoteByEmailRefusesConfigManaged: the CLI path shares the config guard.
func TestDemoteByEmailRefusesConfigManaged(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "admin@h.test", "admin")
	createUser(t, s, "cfg@h.test", "admin")
	svc := newSvc(t, s, []string{"cfg@h.test"})

	if _, err := svc.DemoteByEmail(ctx, "CFG@H.test"); !errors.Is(err, service.ErrConfigManaged) {
		t.Fatalf("DemoteByEmail config admin err = %v, want ErrConfigManaged", err)
	}
}

// TestDemoteByEmailLastAdmin: the CLI cannot lock itself out either.
func TestDemoteByEmailLastAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "only@h.test", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.DemoteByEmail(ctx, "only@h.test"); !errors.Is(err, service.ErrLastAdmin) {
		t.Fatalf("DemoteByEmail last admin err = %v, want ErrLastAdmin", err)
	}
}

// TestSystemRoleChangeAuditsNullActor: promote then demote leaves both audit
// rows with actor_id NULL (build plan, audit_log schema).
func TestSystemRoleChangeAuditsNullActor(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	createUser(t, s, "admin@h.test", "admin") // second admin so demote passes
	svc := newSvc(t, s, nil)

	if _, err := svc.PromoteByEmail(ctx, "cli@h.test"); err != nil {
		t.Fatalf("PromoteByEmail: %v", err)
	}
	if _, err := svc.DemoteByEmail(ctx, "cli@h.test"); err != nil {
		t.Fatalf("DemoteByEmail: %v", err)
	}
	if n := countAuditBySystem(t, s, "user.role_change"); n != 2 {
		t.Fatalf("system role-change rows = %d, want 2", n)
	}
}
