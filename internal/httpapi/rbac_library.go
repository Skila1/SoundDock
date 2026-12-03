package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sounddock/sounddock/internal/minilib"
)

// Library access per group. A group's library_grants row allows the actions in
// `actions` and denies the ones in `denied`; anything in neither is inherited
// from the groups below it (see migration 0036).

var libraryActionOrder = []string{"read", "stream", "write"}

type libraryRef struct {
	ID   uuid.UUID
	Name string
}

func loadLibraries(ctx context.Context, db minilib.DB) ([]libraryRef, error) {
	rows, err := db.Query(ctx, `SELECT id, name FROM libraries ORDER BY lower(name)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []libraryRef
	for rows.Next() {
		var l libraryRef
		if rows.Scan(&l.ID, &l.Name) == nil {
			out = append(out, l)
		}
	}
	return out, rows.Err()
}

// groupLibraryRules returns each group's own library settings:
// role -> library -> action -> allow|deny.
func groupLibraryRules(ctx context.Context, db minilib.DB) (map[uuid.UUID]map[uuid.UUID]map[string]groupRule, error) {
	rows, err := db.Query(ctx, `SELECT role_id, library_id, actions, denied FROM library_grants WHERE role_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[uuid.UUID]map[string]groupRule{}
	for rows.Next() {
		var role, lib uuid.UUID
		var allow, deny []string
		if rows.Scan(&role, &lib, &allow, &deny) != nil {
			continue
		}
		m := map[string]groupRule{}
		for _, a := range deny {
			if _, ok := knownLibraryGrantActions[a]; ok {
				m[a] = ruleDeny
			}
		}
		for _, a := range allow {
			if _, ok := knownLibraryGrantActions[a]; ok {
				m[a] = ruleAllow
			}
		}
		if len(m) == 0 {
			continue
		}
		if out[role] == nil {
			out[role] = map[uuid.UUID]map[string]groupRule{}
		}
		out[role][lib] = m
	}
	return out, rows.Err()
}

// resolveLibrary finds a library by id or, failing that, by name.
func resolveLibrary(libs []libraryRef, key string) (libraryRef, bool) {
	key = strings.TrimSpace(key)
	if id, err := uuid.Parse(key); err == nil {
		for _, l := range libs {
			if l.ID == id {
				return l, true
			}
		}
	}
	for _, l := range libs {
		if strings.EqualFold(l.Name, key) {
			return l, true
		}
	}
	return libraryRef{}, false
}

// setGroupLibraryRules applies library rules, keyed by library id or name, to
// a group. Only the actions named change.
func setGroupLibraryRules(ctx context.Context, db minilib.DB, roleID uuid.UUID, roleName string, rules map[string]map[string]string) error {
	if len(rules) == 0 {
		return nil
	}
	if roleName == roleAdministrator {
		return errors.New("Administrator always has every library")
	}
	libs, err := loadLibraries(ctx, db)
	if err != nil {
		return err
	}
	for key, actions := range rules {
		lib, ok := resolveLibrary(libs, key)
		if !ok {
			return fmt.Errorf("no library called %q", key)
		}
		var allow, deny, clear []string
		for action, v := range actions {
			action = strings.ToLower(strings.TrimSpace(action))
			switch action {
			case "browse":
				action = "read"
			case "play":
				action = "stream"
			case "change":
				action = "write"
			}
			if _, ok := knownLibraryGrantActions[action]; !ok {
				return fmt.Errorf("%s: unknown library action %q (use read, stream or write)", lib.Name, action)
			}
			rule, ok := parseRule(v)
			if !ok {
				return fmt.Errorf("%s %s: use allow, deny or inherit, not %q", lib.Name, action, v)
			}
			switch rule {
			case ruleAllow:
				allow = append(allow, action)
			case ruleDeny:
				deny = append(deny, action)
			default:
				clear = append(clear, action)
			}
		}
		touched := append(append(append([]string{}, allow...), deny...), clear...)
		if _, err := db.Exec(ctx, `
			INSERT INTO library_grants (library_id, role_id, actions, denied)
			SELECT $1, $2, '{}', '{}'
			WHERE NOT EXISTS (SELECT 1 FROM library_grants WHERE library_id=$1 AND role_id=$2)`, lib.ID, roleID); err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			UPDATE library_grants SET
				actions = ARRAY(SELECT DISTINCT x FROM unnest(actions || $3::text[]) x WHERE x <> ALL ($5::text[]) OR x = ANY ($3::text[])),
				denied  = ARRAY(SELECT DISTINCT x FROM unnest(denied || $4::text[]) x WHERE x <> ALL ($5::text[]) OR x = ANY ($4::text[]))
			WHERE library_id=$1 AND role_id=$2`, lib.ID, roleID, nonNil(allow), nonNil(deny), touched); err != nil {
			return err
		}
		// A group row with nothing left to say inherits everything.
		if _, err := db.Exec(ctx, `
			DELETE FROM library_grants WHERE library_id=$1 AND role_id=$2
			AND NOT (actions && ARRAY['read','stream','write','admin']) AND cardinality(denied)=0`, lib.ID, roleID); err != nil {
			return err
		}
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// libraryRulesJSON shapes one group's rules for the API, keyed by library id.
func libraryRulesJSON(m map[uuid.UUID]map[string]groupRule) map[string]map[string]groupRule {
	out := map[string]map[string]groupRule{}
	for lib, actions := range m {
		out[lib.String()] = actions
	}
	return out
}

// libraryRulesByName shapes one group's rules for the JSON export.
func libraryRulesByName(m map[uuid.UUID]map[string]groupRule, libs []libraryRef) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, l := range libs {
		if actions, ok := m[l.ID]; ok {
			a := map[string]string{}
			for k, v := range actions {
				a[k] = string(v)
			}
			out[l.Name] = a
		}
	}
	return out
}

// diffLibraryRules lists what changed for one group, by library name.
func diffLibraryRules(before, after map[uuid.UUID]map[string]groupRule, libs []libraryRef) []string {
	var out []string
	for _, l := range libs {
		for _, a := range libraryActionOrder {
			b, n := before[l.ID][a], after[l.ID][a]
			if b == "" {
				b = ruleInherit
			}
			if n == "" {
				n = ruleInherit
			}
			if b != n {
				out = append(out, fmt.Sprintf("library %s %s %s -> %s", l.Name, a, b, n))
			}
		}
	}
	sort.Strings(out)
	return out
}

// adminUserLibraryGrants lists library access given to one person directly,
// on top of what their groups decide.
func (s *Server) adminUserLibraryGrants(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, 400, "invalid", "invalid user id")
		return
	}
	rows, err := s.Pool.Query(r.Context(), `
		SELECT g.id::text, g.library_id::text, l.name, g.actions
		FROM library_grants g JOIN libraries l ON l.id=g.library_id
		WHERE g.user_id=$1 ORDER BY lower(l.name)`, id)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var gid, lib, name string
		var actions []string
		if rows.Scan(&gid, &lib, &name, &actions) == nil {
			out = append(out, map[string]any{"id": gid, "library_id": lib, "library": name, "actions": nonNil(actions)})
		}
	}
	writeJSON(w, 200, out)
}
