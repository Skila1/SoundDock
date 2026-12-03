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
	"github.com/jackc/pgx/v5"
	"github.com/sounddock/sounddock/internal/minilib"
)

// Groups form an order. Administrator is always highest and has every
// permission; User is always lowest. Each group sets each permission to
// allow, deny or inherit (no row): inherit takes the value of the next group
// below, and User's inherit means off. A person gets the permissions of their
// highest group. The views role_effective_permissions and
// user_effective_permissions (migration 0035) hold the rules.

const (
	roleAdministrator = "Administrator"
	roleUser          = "User"
	adminPosition     = 1000000
)

type groupRule string

const (
	ruleAllow   groupRule = "allow"
	ruleDeny    groupRule = "deny"
	ruleInherit groupRule = "inherit"
)

func parseRule(v string) (groupRule, bool) {
	switch groupRule(strings.ToLower(strings.TrimSpace(v))) {
	case ruleAllow, "yes", "on", "true":
		return ruleAllow, true
	case ruleDeny, "no", "off", "false":
		return ruleDeny, true
	case ruleInherit, "", "default", "unset":
		return ruleInherit, true
	}
	return "", false
}

type groupInfo struct {
	ID          uuid.UUID
	Name        string
	Description string
	System      bool
	Position    int
	Members     int
}

func loadGroups(ctx context.Context, db minilib.DB) ([]groupInfo, error) {
	rows, err := db.Query(ctx, `
		SELECT r.id, r.name, r.description, r.is_system, r.position,
			(SELECT count(*) FROM user_roles ur WHERE ur.role_id=r.id)
		FROM roles r ORDER BY r.position DESC, r.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []groupInfo
	for rows.Next() {
		var g groupInfo
		if err := rows.Scan(&g.ID, &g.Name, &g.Description, &g.System, &g.Position, &g.Members); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// groupRules is each group's own allow/deny settings.
func groupRules(ctx context.Context, db minilib.DB) (map[uuid.UUID]map[string]groupRule, error) {
	rows, err := db.Query(ctx, `SELECT rp.role_id, p.name, rp.allowed FROM role_permissions rp JOIN permissions p ON p.id=rp.permission_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[string]groupRule{}
	for rows.Next() {
		var id uuid.UUID
		var name string
		var allowed bool
		if err := rows.Scan(&id, &name, &allowed); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]groupRule{}
		}
		if allowed {
			out[id][name] = ruleAllow
		} else {
			out[id][name] = ruleDeny
		}
	}
	return out, rows.Err()
}

func (s *Server) adminRoles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	groups, err := loadGroups(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	rules, err := groupRules(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	names := map[uuid.UUID]string{}
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	type eff struct {
		Allowed bool    `json:"allowed"`
		From    *string `json:"from"`
	}
	effective := map[uuid.UUID]map[string]eff{}
	rows, err := s.Pool.Query(ctx, `SELECT role_id, permission, allowed, source_role_id FROM role_effective_permissions`)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	for rows.Next() {
		var id uuid.UUID
		var perm string
		var allowed bool
		var src *uuid.UUID
		if rows.Scan(&id, &perm, &allowed, &src) != nil {
			continue
		}
		if effective[id] == nil {
			effective[id] = map[string]eff{}
		}
		e := eff{Allowed: allowed}
		if src != nil {
			n := names[*src]
			e.From = &n
		}
		effective[id][perm] = e
	}
	rows.Close()
	libRules, err := groupLibraryRules(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	links, _ := s.roleDiscordLinks(ctx, uuid.Nil)
	out := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		own := map[string]groupRule{}
		for k, v := range rules[g.ID] {
			own[k] = v
		}
		var allowed []string
		for perm, e := range effective[g.ID] {
			if e.Allowed {
				allowed = append(allowed, perm)
			}
		}
		sort.Strings(allowed)
		if allowed == nil {
			allowed = []string{}
		}
		lock := ""
		switch g.Name {
		case roleAdministrator:
			lock = "top"
		case roleUser:
			lock = "bottom"
		}
		dl := any(links[g.ID.String()])
		if links[g.ID.String()] == nil {
			dl = []any{}
		}
		out = append(out, map[string]any{
			"id": g.ID.String(), "name": g.Name, "description": g.Description, "is_system": g.System,
			"position": g.Position, "locked": lock, "member_count": g.Members,
			"permissions": allowed, "rules": own, "effective": effective[g.ID], "discord_links": dl,
			"library_rules": libraryRulesJSON(libRules[g.ID]),
		})
	}
	writeJSON(w, 200, out)
}

// setGroupRules applies rules to a group. With replace, permissions not named
// go back to inherit.
func setGroupRules(ctx context.Context, db minilib.DB, roleID uuid.UUID, roleName string, rules map[string]string, replace bool) error {
	if roleName == roleAdministrator {
		return errors.New("Administrator always has every permission")
	}
	known := map[string]bool{}
	rows, err := db.Query(ctx, `SELECT name FROM permissions`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			known[n] = true
		}
	}
	rows.Close()
	parsed := map[string]groupRule{}
	for perm, v := range rules {
		perm = strings.TrimSpace(perm)
		if perm == "admin" {
			return errors.New("only the Administrator group can have the admin permission")
		}
		if !known[perm] {
			return fmt.Errorf("unknown permission %q", perm)
		}
		rule, ok := parseRule(v)
		if !ok {
			return fmt.Errorf("%s: use allow, deny or inherit, not %q", perm, v)
		}
		parsed[perm] = rule
	}
	if replace {
		if _, err := db.Exec(ctx, `DELETE FROM role_permissions WHERE role_id=$1`, roleID); err != nil {
			return err
		}
	}
	for perm, rule := range parsed {
		var err error
		if rule == ruleInherit {
			_, err = db.Exec(ctx, `DELETE FROM role_permissions WHERE role_id=$1 AND permission_id=(SELECT id FROM permissions WHERE name=$2)`, roleID, perm)
		} else {
			_, err = db.Exec(ctx, `
				INSERT INTO role_permissions (role_id, permission_id, allowed)
				SELECT $1, id, $3 FROM permissions WHERE name=$2
				ON CONFLICT (role_id, permission_id) DO UPDATE SET allowed=EXCLUDED.allowed`, roleID, perm, rule == ruleAllow)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// legacyRules turns an old "permissions" allow-list into rules: listed ones
// allowed, everything else inherited.
func legacyRules(perms []string) map[string]string {
	out := map[string]string{}
	for _, p := range perms {
		if p = strings.TrimSpace(p); p != "" && p != "admin" {
			out[p] = string(ruleAllow)
		}
	}
	return out
}

func validGroupName(name string) error {
	if name == "" {
		return errors.New("name required")
	}
	if len([]rune(name)) > 64 {
		return errors.New("name is too long")
	}
	return nil
}

func isReservedGroupName(name string) bool {
	return strings.EqualFold(name, roleAdministrator) || strings.EqualFold(name, roleUser)
}

// createGroup adds a group just above User, so until it is given rules it
// behaves like User.
func createGroup(ctx context.Context, db minilib.DB, name, desc string) (uuid.UUID, error) {
	if _, err := db.Exec(ctx, `UPDATE roles SET position=position+1 WHERE position>=1 AND name<>$1`, roleAdministrator); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := db.QueryRow(ctx, `INSERT INTO roles (name, description, is_system, position) VALUES ($1,$2,false,1) RETURNING id`, name, desc).Scan(&id)
	return id, err
}

func (s *Server) adminCreateRole(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Permissions  []string                     `json:"permissions"`
		Rules        map[string]string            `json:"rules"`
		LibraryRules map[string]map[string]string `json:"library_rules"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	if err := validGroupName(name); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	if isReservedGroupName(name) {
		writeErr(w, 400, "invalid", "that name is reserved")
		return
	}
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer tx.Rollback(ctx)
	id, err := createGroup(ctx, tx, name, strings.TrimSpace(body.Description))
	if err != nil {
		writeErr(w, 400, "role", "a group with that name already exists")
		return
	}
	rules := body.Rules
	if rules == nil && body.Permissions != nil {
		rules = legacyRules(body.Permissions)
	}
	if err := setGroupRules(ctx, tx, id, name, rules, false); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	if err := setGroupLibraryRules(ctx, tx, id, name, body.LibraryRules); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	s.Audit.Event(ctx, &currentUser(r).ID, "role.create", name, r.RemoteAddr, nil)
	writeJSON(w, 201, map[string]any{"id": id})
}

func (s *Server) adminPatchRole(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, 400, "invalid", "invalid role id")
		return
	}
	ctx := r.Context()
	var name string
	var system bool
	if err := s.Pool.QueryRow(ctx, `SELECT name, is_system FROM roles WHERE id=$1`, id).Scan(&name, &system); err != nil {
		writeErr(w, 404, "not_found", "group not found")
		return
	}
	var body struct {
		Name        *string           `json:"name"`
		Description *string           `json:"description"`
		Permissions []string          `json:"permissions"`
		Rules        map[string]string            `json:"rules"`
		Replace      bool                         `json:"replace"`
		LibraryRules map[string]map[string]string `json:"library_rules"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer tx.Rollback(ctx)
	if body.Name != nil {
		n := strings.TrimSpace(*body.Name)
		if err := validGroupName(n); err != nil {
			writeErr(w, 400, "invalid", err.Error())
			return
		}
		if n != name {
			if system {
				writeErr(w, 400, "system", "built-in groups cannot be renamed")
				return
			}
			if isReservedGroupName(n) {
				writeErr(w, 400, "invalid", "that name is reserved")
				return
			}
			if _, err := tx.Exec(ctx, `UPDATE roles SET name=$2 WHERE id=$1`, id, n); err != nil {
				writeErr(w, 400, "role", "a group with that name already exists")
				return
			}
		}
	}
	if body.Description != nil {
		_, _ = tx.Exec(ctx, `UPDATE roles SET description=$2 WHERE id=$1`, id, strings.TrimSpace(*body.Description))
	}
	rules, replace := body.Rules, body.Replace
	if rules == nil && body.Permissions != nil {
		rules, replace = legacyRules(body.Permissions), true
	}
	if rules != nil || replace {
		if err := setGroupRules(ctx, tx, id, name, rules, replace); err != nil {
			writeErr(w, 400, "invalid", err.Error())
			return
		}
	}
	if err := setGroupLibraryRules(ctx, tx, id, name, body.LibraryRules); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	meta := map[string]any{}
	if rules != nil {
		meta["rules"] = rules
	}
	if body.LibraryRules != nil {
		meta["library_rules"] = body.LibraryRules
	}
	s.Audit.Event(ctx, &currentUser(r).ID, "role.patch", id.String(), r.RemoteAddr, meta)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// setGroupOrder places the named middle groups, highest first, between
// Administrator and User. Groups not named keep their order below them.
func setGroupOrder(ctx context.Context, db minilib.DB, highestFirst []string) error {
	groups, err := loadGroups(ctx, db)
	if err != nil {
		return err
	}
	byName := map[string]groupInfo{}
	for _, g := range groups {
		byName[strings.ToLower(g.Name)] = g
	}
	var ordered []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, n := range highestFirst {
		g, ok := byName[strings.ToLower(strings.TrimSpace(n))]
		if !ok {
			return fmt.Errorf("unknown group %q in order", n)
		}
		if g.Name == roleAdministrator || g.Name == roleUser {
			return fmt.Errorf("%s always stays at the %s", g.Name, map[bool]string{true: "top", false: "bottom"}[g.Name == roleAdministrator])
		}
		if seen[g.ID] {
			return fmt.Errorf("%s is listed twice in order", g.Name)
		}
		seen[g.ID] = true
		ordered = append(ordered, g.ID)
	}
	for _, g := range groups { // already highest first
		if g.Name != roleAdministrator && g.Name != roleUser && !seen[g.ID] {
			ordered = append(ordered, g.ID)
		}
	}
	for i, id := range ordered {
		if _, err := db.Exec(ctx, `UPDATE roles SET position=$2 WHERE id=$1`, id, len(ordered)-i); err != nil {
			return err
		}
	}
	_, err = db.Exec(ctx, `UPDATE roles SET position=CASE name WHEN $1 THEN $2 ELSE 0 END WHERE name IN ($1,$3)`, roleAdministrator, adminPosition, roleUser)
	return err
}

func (s *Server) adminRoleOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Order []string `json:"order"`
		IDs   []string `json:"ids"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	ctx := r.Context()
	order := body.Order
	if len(body.IDs) > 0 {
		order = nil
		for _, raw := range body.IDs {
			var n string
			if err := s.Pool.QueryRow(ctx, `SELECT name FROM roles WHERE id::text=$1`, raw).Scan(&n); err != nil {
				writeErr(w, 400, "invalid", "unknown group "+raw)
				return
			}
			order = append(order, n)
		}
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer tx.Rollback(ctx)
	if err := setGroupOrder(ctx, tx, order); err != nil {
		writeErr(w, 400, "invalid", err.Error())
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	s.Audit.Event(ctx, &currentUser(r).ID, "role.order", "", r.RemoteAddr, map[string]any{"order": order})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// --- JSON export and import ---

type groupsFile struct {
	Version int         `json:"version,omitempty"`
	Order   []string    `json:"order,omitempty"`
	Groups  []groupSpec `json:"groups"`
}

type groupSpec struct {
	Name          string            `json:"name"`
	Rename        string            `json:"rename,omitempty"`
	Description   *string           `json:"description,omitempty"`
	Rules         map[string]string `json:"rules,omitempty"`
	ReplaceRules  bool              `json:"replace_rules,omitempty"`
	// Libraries maps a library name (or id) to {read|stream|write: rule}.
	Libraries map[string]map[string]string `json:"libraries,omitempty"`
	Members       *[]string         `json:"members,omitempty"`
	AddMembers    []string          `json:"add_members,omitempty"`
	RemoveMembers []string          `json:"remove_members,omitempty"`
	Delete        bool              `json:"delete,omitempty"`
}

func (s *Server) adminRolesExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	groups, err := loadGroups(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	rules, err := groupRules(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	members := map[uuid.UUID][]string{}
	rows, err := s.Pool.Query(ctx, `SELECT ur.role_id, u.username FROM user_roles ur JOIN users u ON u.id=ur.user_id ORDER BY lower(u.username)`)
	if err == nil {
		for rows.Next() {
			var id uuid.UUID
			var n string
			if rows.Scan(&id, &n) == nil {
				members[id] = append(members[id], n)
			}
		}
		rows.Close()
	}
	libRules, err := groupLibraryRules(ctx, s.Pool)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	libs, _ := loadLibraries(ctx, s.Pool)
	out := groupsFile{Version: 1, Order: []string{}}
	for _, g := range groups {
		if g.Name == roleAdministrator {
			continue
		}
		if g.Name != roleUser {
			out.Order = append(out.Order, g.Name)
		}
		d := g.Description
		spec := groupSpec{Name: g.Name, Description: &d, Rules: map[string]string{}}
		for k, v := range rules[g.ID] {
			spec.Rules[k] = string(v)
		}
		if lr := libraryRulesByName(libRules[g.ID], libs); len(lr) > 0 {
			spec.Libraries = lr
		}
		m := members[g.ID]
		if m == nil {
			m = []string{}
		}
		spec.Members = &m
		out.Groups = append(out.Groups, spec)
	}
	writeJSON(w, 200, out)
}

// adminRolesImport applies a groups file in one transaction. With
// ?dry_run=1 it reports what would change and saves nothing.
func (s *Server) adminRolesImport(w http.ResponseWriter, r *http.Request) {
	var file groupsFile
	if err := decodeJSON(r, &file); err != nil {
		writeErr(w, 400, "invalid_json", "that is not valid JSON: "+err.Error())
		return
	}
	dry := r.URL.Query().Get("dry_run") == "1" || r.URL.Query().Get("dry_run") == "true"
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	defer tx.Rollback(ctx)
	changes, err := s.applyGroupsFile(ctx, tx, file)
	if err != nil {
		writeJSON(w, 400, map[string]any{"code": "invalid", "message": err.Error(), "changes": changes})
		return
	}
	if !dry {
		if err := tx.Commit(ctx); err != nil {
			writeErr(w, 500, "db", err.Error())
			return
		}
		s.Audit.Event(ctx, &currentUser(r).ID, "role.import", "", r.RemoteAddr, map[string]any{"changes": len(changes)})
	}
	if changes == nil {
		changes = []string{}
	}
	writeJSON(w, 200, map[string]any{"dry_run": dry, "changes": changes})
}

func (s *Server) applyGroupsFile(ctx context.Context, tx pgx.Tx, file groupsFile) ([]string, error) {
	var changes []string
	note := func(format string, args ...any) { changes = append(changes, fmt.Sprintf(format, args...)) }
	before, err := groupRules(ctx, tx)
	if err != nil {
		return nil, err
	}
	libsBefore, err := groupLibraryRules(ctx, tx)
	if err != nil {
		return nil, err
	}
	libs, err := loadLibraries(ctx, tx)
	if err != nil {
		return nil, err
	}
	for i, spec := range file.Groups {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			return changes, fmt.Errorf("group %d has no name", i+1)
		}
		var id uuid.UUID
		var cur string
		var system bool
		err := tx.QueryRow(ctx, `SELECT id, name, is_system FROM roles WHERE lower(name)=lower($1)`, name).Scan(&id, &cur, &system)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if spec.Delete {
				note("%s: not found, nothing to delete", name)
				continue
			}
			if err := validGroupName(name); err != nil {
				return changes, fmt.Errorf("%s: %v", name, err)
			}
			if isReservedGroupName(name) {
				return changes, fmt.Errorf("%s: that name is reserved", name)
			}
			desc := ""
			if spec.Description != nil {
				desc = strings.TrimSpace(*spec.Description)
			}
			if id, err = createGroup(ctx, tx, name, desc); err != nil {
				return changes, fmt.Errorf("%s: %v", name, err)
			}
			cur = name
			note("%s: new group", name)
		case err != nil:
			return changes, err
		}
		if cur == roleAdministrator && (spec.Rules != nil || spec.ReplaceRules || spec.Libraries != nil || spec.Delete || spec.Rename != "") {
			return changes, errors.New("Administrator always has every permission and cannot be changed here")
		}
		if spec.Delete {
			if system {
				return changes, fmt.Errorf("%s is built in and cannot be deleted", cur)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM roles WHERE id=$1`, id); err != nil {
				return changes, err
			}
			note("%s: deleted", cur)
			continue
		}
		if n := strings.TrimSpace(spec.Rename); n != "" && n != cur {
			if system {
				return changes, fmt.Errorf("%s is built in and cannot be renamed", cur)
			}
			if err := validGroupName(n); err != nil || isReservedGroupName(n) {
				return changes, fmt.Errorf("%s: cannot rename to %q", cur, n)
			}
			if _, err := tx.Exec(ctx, `UPDATE roles SET name=$2 WHERE id=$1`, id, n); err != nil {
				return changes, fmt.Errorf("%s: a group called %q already exists", cur, n)
			}
			note("%s: renamed to %s", cur, n)
			cur = n
		}
		if spec.Description != nil {
			var old string
			_ = tx.QueryRow(ctx, `SELECT description FROM roles WHERE id=$1`, id).Scan(&old)
			if d := strings.TrimSpace(*spec.Description); d != old {
				_, _ = tx.Exec(ctx, `UPDATE roles SET description=$2 WHERE id=$1`, id, d)
				note("%s: description changed", cur)
			}
		}
		if spec.Rules != nil || spec.ReplaceRules {
			if err := setGroupRules(ctx, tx, id, cur, spec.Rules, spec.ReplaceRules); err != nil {
				return changes, fmt.Errorf("%s: %v", cur, err)
			}
			after, _ := groupRules(ctx, tx)
			for _, c := range diffRules(before[id], after[id]) {
				note("%s: %s", cur, c)
			}
		}
		if len(spec.Libraries) > 0 {
			if err := setGroupLibraryRules(ctx, tx, id, cur, spec.Libraries); err != nil {
				return changes, fmt.Errorf("%s: %v", cur, err)
			}
			after, _ := groupLibraryRules(ctx, tx)
			for _, c := range diffLibraryRules(libsBefore[id], after[id], libs) {
				note("%s: %s", cur, c)
			}
		}
		if spec.Members != nil || len(spec.AddMembers) > 0 || len(spec.RemoveMembers) > 0 {
			cs, err := setGroupMembers(ctx, tx, id, cur, spec)
			if err != nil {
				return changes, fmt.Errorf("%s: %v", cur, err)
			}
			for _, c := range cs {
				note("%s: %s", cur, c)
			}
		}
	}
	if file.Order != nil {
		old, _ := loadGroups(ctx, tx)
		if err := setGroupOrder(ctx, tx, file.Order); err != nil {
			return changes, err
		}
		now, _ := loadGroups(ctx, tx)
		if orderNames(old) != orderNames(now) {
			note("Order: %s", orderNames(now))
		}
	}
	var admins int
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM user_roles ur JOIN roles r ON r.id=ur.role_id JOIN users u ON u.id=ur.user_id WHERE r.name=$1 AND NOT u.disabled`, roleAdministrator).Scan(&admins)
	if admins == 0 {
		return changes, errors.New("this would leave nobody in Administrator")
	}
	return changes, nil
}

func orderNames(gs []groupInfo) string {
	names := make([]string, 0, len(gs))
	for _, g := range gs {
		names = append(names, g.Name)
	}
	return strings.Join(names, " > ")
}

func diffRules(before, after map[string]groupRule) []string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		b, a := before[k], after[k]
		if b == "" {
			b = ruleInherit
		}
		if a == "" {
			a = ruleInherit
		}
		if a != b {
			out = append(out, fmt.Sprintf("%s %s -> %s", k, b, a))
		}
	}
	sort.Strings(out)
	return out
}

func setGroupMembers(ctx context.Context, tx pgx.Tx, roleID uuid.UUID, roleName string, spec groupSpec) ([]string, error) {
	lookup := func(name string) (uuid.UUID, error) {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE lower(username)=lower($1)`, strings.TrimSpace(name)).Scan(&id)
		if err != nil {
			return uuid.Nil, fmt.Errorf("no user called %q", name)
		}
		return id, nil
	}
	current := map[uuid.UUID]string{}
	rows, err := tx.Query(ctx, `SELECT u.id, u.username FROM user_roles ur JOIN users u ON u.id=ur.user_id WHERE ur.role_id=$1`, roleID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var n string
		if rows.Scan(&id, &n) == nil {
			current[id] = n
		}
	}
	rows.Close()
	want := map[uuid.UUID]bool{}
	for id := range current {
		want[id] = true
	}
	if spec.Members != nil {
		want = map[uuid.UUID]bool{}
		for _, n := range *spec.Members {
			id, err := lookup(n)
			if err != nil {
				return nil, err
			}
			want[id] = true
		}
	}
	for _, n := range spec.AddMembers {
		id, err := lookup(n)
		if err != nil {
			return nil, err
		}
		want[id] = true
	}
	for _, n := range spec.RemoveMembers {
		id, err := lookup(n)
		if err != nil {
			return nil, err
		}
		delete(want, id)
	}
	var out []string
	for id, n := range current {
		if !want[id] {
			if _, err := tx.Exec(ctx, `DELETE FROM user_roles WHERE user_id=$1 AND role_id=$2`, id, roleID); err != nil {
				return nil, err
			}
			out = append(out, "removed "+n)
		}
	}
	for id := range want {
		if _, ok := current[id]; ok {
			continue
		}
		var n string
		_ = tx.QueryRow(ctx, `SELECT username FROM users WHERE id=$1`, id).Scan(&n)
		if _, err := tx.Exec(ctx, `INSERT INTO user_roles (user_id, role_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, roleID); err != nil {
			return nil, err
		}
		out = append(out, "added "+n)
	}
	sort.Strings(out)
	return out, nil
}
