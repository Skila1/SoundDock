package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sounddock/sounddock/internal/audit"
	"github.com/sounddock/sounddock/internal/auth"
)

type hierFixture struct {
	t      *testing.T
	s      *Server
	admin  *auth.User
	tag    string
	users  []uuid.UUID
	groups []string
}

func newHierFixture(t *testing.T) *hierFixture {
	pool := testPool(t)
	f := &hierFixture{t: t, s: &Server{Pool: pool, Auth: auth.New(pool), Audit: audit.New(pool)}, tag: "h" + uuid.NewString()[:6]}
	f.admin = &auth.User{ID: f.user("admin", "Administrator"), IsAdmin: true}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM users WHERE id = ANY($1)`, f.users)
		for _, g := range f.groups {
			_, _ = pool.Exec(c, `DELETE FROM roles WHERE name=$1`, g)
		}
	})
	return f
}

func (f *hierFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.s.Pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// user makes an account in the named groups and returns its id.
func (f *hierFixture) user(name string, groups ...string) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.users = append(f.users, id)
	f.exec(`INSERT INTO users (id, username, password_hash) VALUES ($1,$2,'x')`, id, f.tag+"-"+name)
	for _, g := range groups {
		f.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name=$2`, id, g)
	}
	return id
}

func (f *hierFixture) group(name string, rules map[string]string) string {
	f.t.Helper()
	full := f.tag + "-" + name
	f.groups = append(f.groups, full)
	code, got := f.call(f.s.adminCreateRole, http.MethodPost, map[string]any{"name": full, "rules": rules})
	if code != 201 {
		f.t.Fatalf("create %s: %d %v", full, code, got)
	}
	return full
}

func (f *hierFixture) call(h http.HandlerFunc, method string, body any, params ...string) (int, map[string]any) {
	f.t.Helper()
	sf := shareFixture{s: f.s}
	return sf.do(f.t, f.admin, h, method, "/api/v1/admin/roles", body, params...)
}

func (f *hierFixture) can(id uuid.UUID, perm string) bool {
	f.t.Helper()
	u, err := f.s.Auth.GetUser(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return slices.Contains(u.Permissions, perm)
}

func (f *hierFixture) order(names ...string) {
	f.t.Helper()
	if code, got := f.call(f.s.adminRoleOrder, http.MethodPut, map[string]any{"order": names}); code != 200 {
		f.t.Fatalf("order %d %v", code, got)
	}
}

func TestGroupHierarchyHighestGroupDecides(t *testing.T) {
	f := newHierFixture(t)
	plain := f.user("plain", "User")
	uploader := f.user("uploader", "User", "Uploaders")
	onlyUploader := f.user("only-uploader", "Uploaders")

	// The migration moved uploading from User to Uploaders.
	if f.can(plain, "library.upload") || f.can(plain, "library.import_url") {
		t.Fatal("User should no longer upload")
	}
	if !f.can(plain, "tracks.stream") {
		t.Fatal("User still streams")
	}
	if !f.can(uploader, "library.upload") || !f.can(uploader, "library.import_url") {
		t.Fatal("a higher group's allow beats User's off")
	}
	// Uploaders inherits everything else from User.
	if !f.can(onlyUploader, "tracks.stream") || !f.can(onlyUploader, "library.upload") {
		t.Fatal("Uploaders inherits User's permissions")
	}

	// A higher deny beats a lower allow, even one the person holds directly.
	muted := f.group("muted", map[string]string{"library.upload": "deny", "tracks.stream": "deny"})
	f.order(muted, "Uploaders")
	both := f.user("both", "User", "Uploaders", muted)
	if f.can(both, "library.upload") || f.can(both, "tracks.stream") {
		t.Fatal("a higher deny wins")
	}
	if !f.can(both, "tracks.read") {
		t.Fatal("inherited permissions still apply under a deny group")
	}
	// Move it below Uploaders: Uploaders' own allow wins for upload, and
	// Uploaders now inherits muted's deny on streaming from below.
	f.order("Uploaders", muted)
	if !f.can(both, "library.upload") || f.can(both, "tracks.stream") {
		t.Fatal("after reordering, Uploaders decides and inherits from muted")
	}

	// Administrator always has everything, whatever is below it.
	if !f.can(f.admin.ID, "admin") || !f.can(f.admin.ID, "library.upload") {
		t.Fatal("Administrator has every permission")
	}
}

func TestGroupInheritsFromGroupsBelow(t *testing.T) {
	f := newHierFixture(t)
	mods := f.group("mods", map[string]string{"tracks.delete": "allow"})
	f.order(mods, "Uploaders")
	mod := f.user("mod", mods)
	if !f.can(mod, "tracks.delete") || !f.can(mod, "library.upload") || !f.can(mod, "tracks.stream") {
		t.Fatal("a group inherits from every group below it")
	}
	f.order("Uploaders", mods)
	if f.can(mod, "library.upload") {
		t.Fatal("below Uploaders, mods no longer inherits uploading")
	}
	// The group list reports where each value comes from.
	code, list := f.s.rolesList(t, f.admin)
	if code != 200 {
		t.Fatalf("list %d", code)
	}
	var names []string
	for _, g := range list {
		names = append(names, g["name"].(string))
		if g["name"] == mods {
			eff := g["effective"].(map[string]any)
			if e := eff["tracks.stream"].(map[string]any); e["allowed"] != true || e["from"] != "User" {
				t.Fatalf("stream effective %v", e)
			}
			if e := eff["tracks.delete"].(map[string]any); e["from"] != mods {
				t.Fatalf("delete effective %v", e)
			}
		}
	}
	if names[0] != "Administrator" || names[len(names)-1] != "User" {
		t.Fatalf("order %v", names)
	}
	// Administrator and User cannot move.
	if code, _ := f.call(f.s.adminRoleOrder, http.MethodPut, map[string]any{"order": []string{"User", mods}}); code != 400 {
		t.Fatalf("moving User got %d", code)
	}
	if code, _ := f.call(f.s.adminPatchRole, http.MethodPatch, map[string]any{"rules": map[string]string{"tracks.read": "deny"}}, "id", f.roleID("Administrator")); code != 400 {
		t.Fatalf("changing Administrator got %d", code)
	}
}

func (f *hierFixture) roleID(name string) string {
	var id string
	_ = f.s.Pool.QueryRow(context.Background(), `SELECT id::text FROM roles WHERE name=$1`, name).Scan(&id)
	return id
}

func (s *Server) rolesList(t *testing.T, admin *auth.User) (int, []map[string]any) {
	t.Helper()
	req := authedJSON(admin, http.MethodGet, "/api/v1/admin/roles", nil)
	rec := httptest.NewRecorder()
	s.adminRoles(rec, req)
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return rec.Code, out
}

func TestGroupsJSONImport(t *testing.T) {
	f := newHierFixture(t)
	dj := f.tag + "-dj"
	f.groups = append(f.groups, dj)
	member := f.user("member", "User")
	file := map[string]any{
		"order": []string{dj, "Uploaders"},
		"groups": []map[string]any{
			{"name": dj, "description": "Party hosts", "rules": map[string]string{"tracks.delete": "allow", "library.upload": "deny"}, "add_members": []string{f.tag + "-member"}},
			{"name": "User", "rules": map[string]string{"history.read": "deny"}},
		},
	}
	t.Cleanup(func() {
		f.exec(`INSERT INTO role_permissions (role_id, permission_id, allowed) SELECT r.id, p.id, true FROM roles r, permissions p WHERE r.name='User' AND p.name='history.read' ON CONFLICT (role_id, permission_id) DO UPDATE SET allowed=true`)
	})

	// Dry run reports and saves nothing.
	sf := shareFixture{s: f.s}
	code, got := sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import?dry_run=1", file)
	changes := strings.Join(toStrings(got["changes"]), "\n")
	if code != 200 || got["dry_run"] != true || !strings.Contains(changes, dj+": new group") || !strings.Contains(changes, "library.upload inherit -> deny") || !strings.Contains(changes, "added "+f.tag+"-member") {
		t.Fatalf("dry run %d %v", code, got)
	}
	if f.roleID(dj) != "" {
		t.Fatal("dry run must not save")
	}

	code, got = sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import", file)
	if code != 200 || got["dry_run"] != false {
		t.Fatalf("import %d %v", code, got)
	}
	if !f.can(member, "tracks.delete") || f.can(member, "library.upload") || f.can(member, "history.read") {
		t.Fatal("imported rules not applied")
	}

	// A bad file changes nothing.
	bad := map[string]any{"groups": []map[string]any{
		{"name": dj, "rules": map[string]string{"tracks.delete": "deny"}},
		{"name": "User", "rules": map[string]string{"made.up": "allow"}},
	}}
	code, got = sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import", bad)
	if code != 400 || !strings.Contains(got["message"].(string), "made.up") {
		t.Fatalf("bad import %d %v", code, got)
	}
	if !f.can(member, "tracks.delete") {
		t.Fatal("a failed import must roll back")
	}
	for _, body := range []map[string]any{
		{"groups": []map[string]any{{"name": "Administrator", "rules": map[string]string{"tracks.read": "deny"}}}},
		{"groups": []map[string]any{{"name": "Administrator", "members": []string{}}}},
		{"groups": []map[string]any{{"name": dj, "rules": map[string]string{"admin": "allow"}}}},
		{"groups": []map[string]any{{"name": "User", "delete": true}}},
	} {
		if code, got := sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import", body); code != 400 {
			t.Fatalf("%v accepted: %d %v", body, code, got)
		}
	}

	// Export lists the groups in order, without Administrator.
	code, got = sf.do(t, f.admin, f.s.adminRolesExport, http.MethodGet, "/", nil)
	order := toStrings(got["order"])
	if code != 200 || len(order) < 2 || order[0] != dj || slices.Contains(order, "Administrator") {
		t.Fatalf("export %d order %v", code, order)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestGroupLibraryAccessFollowsOrder(t *testing.T) {
	f := newHierFixture(t)
	ctx := context.Background()
	fix := seedGrantLibs(t, f.s.Pool)
	f.exec(`INSERT INTO library_grants (library_id, role_id, actions) SELECT $1, id, ARRAY['read','stream'] FROM roles WHERE name='User'`, fix.libA)
	plain := f.user("lib-plain", "User")
	blocked := f.user("lib-blocked", "User")
	sees := func(id uuid.UUID, action string) bool {
		return uuidIn(f.s.libraryIDsFor(ctx, &auth.User{ID: id}, action), fix.libA)
	}
	if !sees(plain, "read") || !sees(plain, "stream") || sees(plain, "write") {
		t.Fatal("User's library access applies")
	}

	// A higher group's deny beats User's allow, and the rest is inherited.
	noBrowse := f.group("no-browse", nil)
	if code, got := f.call(f.s.adminPatchRole, http.MethodPatch, map[string]any{"library_rules": map[string]any{fix.libA.String(): map[string]string{"read": "deny", "write": "allow"}}}, "id", f.roleID(noBrowse)); code != 200 {
		t.Fatalf("patch %d %v", code, got)
	}
	f.exec(`INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name=$2`, blocked, noBrowse)
	if sees(blocked, "read") || !sees(blocked, "stream") || !sees(blocked, "write") {
		t.Fatal("the highest group decides library access")
	}
	// The group list reports its own library rules.
	_, list := f.s.rolesList(t, f.admin)
	for _, g := range list {
		if g["name"] == noBrowse {
			lr := g["library_rules"].(map[string]any)[fix.libA.String()].(map[string]any)
			if lr["read"] != "deny" || lr["write"] != "allow" || lr["stream"] != nil {
				t.Fatalf("library_rules %v", lr)
			}
		}
	}
	// Access given to one person still adds on top.
	f.exec(`INSERT INTO library_grants (library_id, user_id, actions) VALUES ($1,$2,ARRAY['read'])`, fix.libA, blocked)
	if !sees(blocked, "read") {
		t.Fatal("a person's own grant adds access")
	}

	// JSON import by library name; inherit clears the setting.
	var libName string
	_ = f.s.Pool.QueryRow(ctx, `SELECT name FROM libraries WHERE id=$1`, fix.libA).Scan(&libName)
	sf := shareFixture{s: f.s}
	file := map[string]any{"groups": []map[string]any{{"name": noBrowse, "libraries": map[string]any{libName: map[string]string{"write": "inherit", "play": "deny"}}}}}
	code, got := sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import", file)
	if code != 200 || !strings.Contains(strings.Join(toStrings(got["changes"]), "\n"), "library "+libName+" stream inherit -> deny") {
		t.Fatalf("import %d %v", code, got)
	}
	if sees(blocked, "write") || sees(blocked, "stream") {
		t.Fatal("imported library rules apply")
	}
	bad := map[string]any{"groups": []map[string]any{{"name": "Administrator", "libraries": map[string]any{libName: map[string]string{"read": "deny"}}}}}
	if code, _ := sf.do(t, f.admin, f.s.adminRolesImport, http.MethodPost, "/api/v1/admin/roles/import", bad); code != 400 {
		t.Fatalf("Administrator library change accepted: %d", code)
	}
	code, got = sf.do(t, f.admin, f.s.adminRolesExport, http.MethodGet, "/", nil)
	found := false
	for _, g := range got["groups"].([]any) {
		gm := g.(map[string]any)
		if gm["name"] == noBrowse {
			l := gm["libraries"].(map[string]any)[libName].(map[string]any)
			found = l["read"] == "deny" && l["stream"] == "deny"
		}
	}
	if code != 200 || !found {
		t.Fatalf("export library rules missing: %v", got)
	}
}
