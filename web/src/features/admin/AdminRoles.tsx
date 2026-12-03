import { useEffect, useMemo, useState, type DragEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Braces, Check, GripVertical, Link2, Lock, MessageCircle, Plus, RefreshCcw, Search, ShieldCheck, Slash, Trash2, UsersRound, X } from "lucide-react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { ConfirmDialog } from "@/components/ui/alert-dialog";
import { Dialog, DialogContent } from "@/components/ui/dialog";
import { Field } from "@/components/ui/field";
import { Input, Textarea } from "@/components/ui/input";
import { Badge } from "@/components/ui/misc";
import { EmptyState, PageHeader, QueryError } from "@/components/ui/empty";
import { Select } from "@/components/ui/select";
import { errorMessage } from "./adminUi";
import {
  Avatar,
  Chip,
  DiscordRolePicker,
  DiscordServerSelect,
  DrawerSection,
  groupsKey,
  useAdminUsers,
  useDiscordGuilds,
  useDiscordRoleName,
  useGroups,
  userLabel,
  usersKey,
  type AdminUserRow,
  type DiscordGuild,
  type DiscordLink,
  type GroupRow
} from "./iam/iamShared";
import { areasFor, permissionLabel } from "./iam/permissions";

type Permission = { name: string; description: string };
export type Rule = "allow" | "deny" | "inherit";
type Tab = "permissions" | "members" | "display" | "discord";

/**
 * What a group gets for a permission when it inherits: the nearest group below
 * it (in list order, highest first) with its own setting, or off.
 */
export function inheritedFrom(groups: GroupRow[], index: number, perm: string): { allowed: boolean; from: string | null } {
  for (let i = index + 1; i < groups.length; i++) {
    const r = groups[i].rules?.[perm];
    if (r) return { allowed: r === "allow", from: groups[i].name };
  }
  return { allowed: false, from: null };
}

type LibraryAction = "read" | "stream" | "write";
type LibraryRow = { id: string; name: string };
const LIB_ACTIONS: { id: LibraryAction; label: string; help: string }[] = [
  { id: "read", label: "Browse", help: "See it in lists and search" },
  { id: "stream", label: "Play", help: "Stream its songs" },
  { id: "write", label: "Change", help: "Upload, edit and remove songs" }
];
const libKey = (lib: string, action: LibraryAction) => `lib:${lib}:${action}`;

/** One flat rule map per group: permission names plus lib:<id>:<action> keys. */
function flatRules(g: GroupRow): Record<string, "allow" | "deny"> {
  const out: Record<string, "allow" | "deny"> = { ...(g.rules || {}) };
  for (const [lib, actions] of Object.entries(g.library_rules || {})) {
    for (const [a, r] of Object.entries(actions || {})) if (r) out[libKey(lib, a as LibraryAction)] = r;
  }
  return out;
}

/** Splits changed flat rules back into permission rules and library rules. */
function splitRules(changed: Record<string, Rule>) {
  const rules: Record<string, Rule> = {};
  const library_rules: Record<string, Record<string, Rule>> = {};
  for (const [k, v] of Object.entries(changed)) {
    if (k.startsWith("lib:")) {
      const [, lib, action] = k.split(":");
      (library_rules[lib] ||= {})[action] = v;
    } else rules[k] = v;
  }
  return { rules, library_rules };
}

export function AdminRoles() {
  const qc = useQueryClient();
  const groups = useGroups();
  const users = useAdminUsers();
  const guilds = useDiscordGuilds();
  const perms = useQuery({ queryKey: ["admin-permissions"], queryFn: () => api.get<Permission[]>("/api/v1/admin/permissions") });
  const [createOpen, setCreateOpen] = useState(false);
  const [jsonOpen, setJsonOpen] = useState(false);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const libs = useQuery({ queryKey: ["libraries"], queryFn: () => api.get<LibraryRow[]>("/api/v1/libraries") });
  const list = useMemo(() => (groups.data || []).map((g) => ({ ...g, rules: flatRules(g) })), [groups.data]);
  const selected = list.find((g) => g.id === selectedId) || list.find((g) => g.locked !== "top") || list[0] || null;
  const refresh = async () => {
    await Promise.all([qc.invalidateQueries({ queryKey: groupsKey }), qc.invalidateQueries({ queryKey: usersKey })]);
  };

  return (
    <div>
      <PageHeader
        title="Groups"
        description="Groups are ordered. A person gets the permissions and library access of their highest group. Each setting can be allowed, denied, or inherited from the groups below."
        actions={
          <>
            <Button variant="secondary" onClick={() => setJsonOpen(true)}><Braces /> JSON</Button>
            <Button onClick={() => setCreateOpen(true)}><Plus /> New group</Button>
          </>
        }
      />
      {groups.isError ? (
        <QueryError message={errorMessage(groups.error, "Could not load groups")} onRetry={() => groups.refetch()} />
      ) : !groups.isLoading && !list.length ? (
        <EmptyState icon={UsersRound} title="No groups yet" action={{ label: "New group", onClick: () => setCreateOpen(true) }} />
      ) : (
        <div className="grid gap-6 lg:grid-cols-[260px_minmax(0,1fr)]">
          <GroupList groups={list} selectedId={selected?.id || null} onSelect={setSelectedId} onChanged={refresh} />
          {selected && (
            <GroupEditor
              key={selected.id}
              group={selected}
              groups={list}
              permissions={perms.data || []}
              libraries={libs.data || []}
              users={users.data || []}
              guilds={guilds.data || []}
              onChanged={refresh}
              onDeleted={() => setSelectedId(null)}
            />
          )}
        </div>
      )}

      <CreateGroupDialog
        open={createOpen}
        onOpenChange={setCreateOpen}
        onCreated={async (id) => {
          await refresh();
          setSelectedId(id || null);
        }}
      />
      <JsonDialog open={jsonOpen} onOpenChange={setJsonOpen} onApplied={refresh} libraryName={libs.data?.[0]?.name} />
    </div>
  );
}

// --- Ordered list, drag to reorder ---

function GroupList({ groups, selectedId, onSelect, onChanged }: { groups: GroupRow[]; selectedId: string | null; onSelect: (id: string) => void; onChanged: () => Promise<void> }) {
  const [dragId, setDragId] = useState<string | null>(null);
  const [overId, setOverId] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const movable = groups.filter((g) => !g.locked);

  const saveOrder = async (ids: string[]) => {
    setSaving(true);
    try {
      await api.put("/api/v1/admin/roles/order", { ids });
      await onChanged();
      toast.success("Order saved");
    } catch (e) {
      toast.error(errorMessage(e, "Could not reorder groups"));
    } finally {
      setSaving(false);
    }
  };

  const move = (id: string, to: number) => {
    const ids = movable.map((g) => g.id).filter((x) => x !== id);
    ids.splice(Math.max(0, Math.min(to, ids.length)), 0, id);
    if (ids.join() !== movable.map((g) => g.id).join()) void saveOrder(ids);
  };

  const onDrop = (e: DragEvent, target: GroupRow) => {
    e.preventDefault();
    setOverId(null);
    if (!dragId || dragId === target.id) return;
    const ids = movable.map((g) => g.id);
    const to = target.locked === "top" ? 0 : target.locked === "bottom" ? ids.length : ids.indexOf(target.id);
    move(dragId, to);
    setDragId(null);
  };

  return (
    <aside className="lg:sticky lg:top-4 lg:self-start">
      <div className="mb-2 flex items-center justify-between px-1 text-xs font-semibold uppercase tracking-wider text-subtle">
        <span>Highest</span>
        {saving && <span className="normal-case tracking-normal">Saving…</span>}
      </div>
      <ol className="space-y-1">
        {groups.map((g) => {
          const locked = !!g.locked;
          const idx = movable.findIndex((x) => x.id === g.id);
          return (
            <li
              key={g.id}
              draggable={!locked && !saving}
              onDragStart={(e) => {
                setDragId(g.id);
                e.dataTransfer.effectAllowed = "move";
              }}
              onDragEnd={() => {
                setDragId(null);
                setOverId(null);
              }}
              onDragOver={(e) => {
                if (!dragId) return;
                e.preventDefault();
                setOverId(g.id);
              }}
              onDragLeave={() => setOverId((o) => (o === g.id ? null : o))}
              onDrop={(e) => onDrop(e, g)}
              className={cn(
                "group/item flex items-center gap-1 rounded-lg transition",
                g.id === selectedId ? "bg-surface-2 text-foreground" : "text-muted hover:bg-surface-2/60 hover:text-foreground",
                dragId === g.id && "opacity-40",
                overId === g.id && dragId !== g.id && "ring-2 ring-accent/50"
              )}
            >
              <span className={cn("flex h-9 w-6 shrink-0 items-center justify-center", locked ? "text-subtle" : "cursor-grab text-subtle active:cursor-grabbing")} aria-hidden>
                {locked ? <Lock className="h-3.5 w-3.5" /> : <GripVertical className="h-4 w-4" />}
              </span>
              <button type="button" className="flex min-w-0 flex-1 items-center gap-2 py-2 pr-1 text-left text-sm" onClick={() => onSelect(g.id)}>
                {g.locked === "top" ? <ShieldCheck className="h-4 w-4 shrink-0 text-accent" /> : <UsersRound className="h-4 w-4 shrink-0" />}
                <span className="min-w-0 flex-1 truncate font-medium">{g.name}</span>
                {!!g.discord_links?.length && <MessageCircle className="h-3.5 w-3.5 shrink-0 text-accent" aria-label="Linked to Discord" />}
                <span className="tabular shrink-0 text-xs text-subtle">{g.member_count ?? 0}</span>
              </button>
              {!locked && (
                <span className="mr-1 hidden shrink-0 gap-0.5 group-hover/item:flex group-focus-within/item:flex">
                  <button type="button" aria-label={`Move ${g.name} up`} disabled={saving || idx === 0} className="rounded p-1 hover:bg-surface-3 disabled:opacity-30" onClick={() => move(g.id, idx - 1)}>
                    <ArrowUp className="h-3.5 w-3.5" />
                  </button>
                  <button type="button" aria-label={`Move ${g.name} down`} disabled={saving || idx === movable.length - 1} className="rounded p-1 hover:bg-surface-3 disabled:opacity-30" onClick={() => move(g.id, idx + 1)}>
                    <ArrowDown className="h-3.5 w-3.5" />
                  </button>
                </span>
              )}
            </li>
          );
        })}
      </ol>
      <div className="mt-2 px-1 text-xs font-semibold uppercase tracking-wider text-subtle">Lowest</div>
      <p className="mt-3 px-1 text-xs text-muted">Drag groups to reorder them. Administrator always stays on top and User at the bottom.</p>
    </aside>
  );
}

// --- Editor ---

function GroupEditor({
  group,
  groups,
  permissions,
  libraries,
  users,
  guilds,
  onChanged,
  onDeleted
}: {
  group: GroupRow;
  groups: GroupRow[];
  permissions: Permission[];
  libraries: LibraryRow[];
  users: AdminUserRow[];
  guilds: DiscordGuild[];
  onChanged: () => Promise<void>;
  onDeleted: () => void;
}) {
  const [tab, setTab] = useState<Tab>("permissions");
  const [name, setName] = useState(group.name);
  const [desc, setDesc] = useState(group.description || "");
  const saved = useMemo(() => group.rules || {}, [group.rules]);
  const [rules, setRules] = useState<Record<string, Rule>>({ ...saved });
  const [busy, setBusy] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const savedKey = JSON.stringify(saved);
  useEffect(() => {
    setRules({ ...saved });
    // Reset when the saved rules change (after a save or import).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [savedKey]);
  useEffect(() => {
    setName(group.name);
    setDesc(group.description || "");
  }, [group.name, group.description]);

  const isAdmin = group.locked === "top";
  const isBottom = group.locked === "bottom";
  const ruleOf = (r: Record<string, Rule>, p: string): Rule => r[p] || "inherit";
  const changed = useMemo(() => {
    const keys = new Set([...Object.keys(saved), ...Object.keys(rules)]);
    const out: Record<string, Rule> = {};
    keys.forEach((k) => {
      if (ruleOf(rules, k) !== ruleOf(saved as Record<string, Rule>, k)) out[k] = ruleOf(rules, k);
    });
    return out;
  }, [rules, saved]);
  const dirty = Object.keys(changed).length > 0 || name.trim() !== group.name || desc.trim() !== (group.description || "");

  async function run(fn: () => Promise<unknown>, ok: string, fail: string) {
    setBusy(true);
    try {
      await fn();
      toast.success(ok);
      await onChanged();
      return true;
    } catch (e) {
      toast.error(errorMessage(e, fail));
      return false;
    } finally {
      setBusy(false);
    }
  }

  const save = () =>
    void run(
      () =>
        api.patch(`/api/v1/admin/roles/${group.id}`, {
          name: group.is_system ? undefined : name.trim(),
          description: desc.trim(),
          ...(isAdmin || !Object.keys(changed).length ? {} : splitRules(changed))
        }),
      "Group saved",
      "Could not save group"
    );
  const reset = () => {
    setRules({ ...saved });
    setName(group.name);
    setDesc(group.description || "");
  };

  const members = users.filter((u) => (u.roles || []).includes(group.name));
  const tabs: { id: Tab; label: string }[] = [
    { id: "permissions", label: "Permissions" },
    { id: "members", label: `Members (${members.length})` },
    { id: "display", label: "Details" },
    { id: "discord", label: "Discord" }
  ];

  return (
    <section className="min-w-0 rounded-2xl border border-border bg-surface-1 shadow-sm">
      <header className="flex flex-wrap items-center gap-2 border-b border-border px-4 pt-4 sm:px-5">
        <div className="mr-auto min-w-0 pb-3">
          <h2 className="flex items-center gap-2 truncate text-lg font-semibold">
            {group.name}
            {group.is_system && <Badge>Built-in</Badge>}
            {isAdmin && <Badge tone="accent">Always highest</Badge>}
            {isBottom && <Badge>Always lowest</Badge>}
          </h2>
          <p className="text-sm text-muted">{group.description || (isAdmin ? "Everything, including these settings" : "No description")}</p>
        </div>
        {!group.is_system && (
          <Button size="sm" variant="ghost" className="mb-3 text-destructive hover:text-destructive" disabled={busy} onClick={() => setConfirmDelete(true)}>
            <Trash2 /> Delete
          </Button>
        )}
        <nav className="-mb-px flex w-full gap-4 overflow-x-auto text-sm" role="tablist">
          {tabs.map((t) => (
            <button
              key={t.id}
              type="button"
              role="tab"
              aria-selected={tab === t.id}
              onClick={() => setTab(t.id)}
              className={cn("whitespace-nowrap border-b-2 pb-2 font-medium transition", tab === t.id ? "border-accent text-foreground" : "border-transparent text-muted hover:text-foreground")}
            >
              {t.label}
            </button>
          ))}
        </nav>
      </header>

      <div className="p-4 sm:p-5">
        {tab === "permissions" &&
          (isAdmin ? (
            <p className="rounded-xl bg-surface-2/60 px-3 py-2 text-sm text-muted">Administrators can do everything, including changing these settings. This can't be changed.</p>
          ) : (
            <PermissionEditor group={group} groups={groups} permissions={permissions} libraries={libraries} rules={rules} onChange={setRules} bottom={isBottom} />
          ))}
        {tab === "members" && <Members group={group} users={users} members={members} busy={busy} run={run} />}
        {tab === "display" && (
          <div className="max-w-md space-y-3">
            <Field label="Name" hint={group.is_system ? "Built-in groups keep their name." : undefined}>
              <Input value={name} disabled={group.is_system} onChange={(e) => setName(e.target.value)} />
            </Field>
            <Field label="Description">
              <Input value={desc} onChange={(e) => setDesc(e.target.value)} placeholder="What this group is for" />
            </Field>
          </div>
        )}
        {tab === "discord" && <DiscordLinks group={group} guilds={guilds} busy={busy} run={run} onChanged={onChanged} />}
      </div>

      {dirty && (
        <div className="sticky bottom-3 z-20 mx-3 mb-3 flex flex-wrap items-center gap-2 rounded-xl border border-border bg-surface-2/95 px-4 py-2.5 shadow-card backdrop-blur sm:mx-5">
          <span className="mr-auto text-sm">You have unsaved changes{Object.keys(changed).length ? ` to ${Object.keys(changed).length} ${Object.keys(changed).length === 1 ? "setting" : "settings"}` : ""}.</span>
          <Button size="sm" variant="ghost" disabled={busy} onClick={reset}>Reset</Button>
          <Button size="sm" disabled={busy} onClick={save}>{busy ? "Saving…" : "Save changes"}</Button>
        </div>
      )}

      <ConfirmDialog
        open={confirmDelete}
        onOpenChange={setConfirmDelete}
        title={`Delete ${group.name}?`}
        description="Members lose what this group gave them, and groups above it stop inheriting from it. Their accounts stay."
        confirmLabel="Delete group"
        destructive
        onConfirm={() => void run(() => api.del(`/api/v1/admin/roles/${group.id}`), "Group deleted", "Could not delete group").then((ok) => ok && onDeleted())}
      />
    </section>
  );
}

function PermissionEditor({
  group,
  groups,
  permissions,
  libraries,
  rules,
  onChange,
  bottom
}: {
  group: GroupRow;
  groups: GroupRow[];
  permissions: Permission[];
  libraries: LibraryRow[];
  rules: Record<string, Rule>;
  onChange: (r: Record<string, Rule>) => void;
  bottom: boolean;
}) {
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const index = groups.findIndex((g) => g.id === group.id);
  const q = query.trim().toLowerCase();
  const areas = useMemo(
    () =>
      areasFor(permissions)
        .map((a) => ({ ...a, perms: a.perms.filter((p) => !q || p.label.toLowerCase().includes(q) || p.help.toLowerCase().includes(q) || p.name.includes(q)) }))
        .filter((a) => a.perms.length),
    [permissions, q]
  );
  const libsShown = libraries.filter((l) => !q || l.name.toLowerCase().includes(q) || "library access browse play change".includes(q));
  const libKeys = libsShown.flatMap((l) => LIB_ACTIONS.map((a) => libKey(l.id, a.id)));
  const visible = [...areas.flatMap((a) => a.perms.map((p) => p.name)), ...libKeys];
  const set = (names: string[], rule: Rule) => {
    const next = { ...rules };
    names.forEach((n) => {
      if (rule === "inherit") delete next[n];
      else next[n] = rule;
    });
    onChange(next);
  };
  const togglePick = (names: string[], on: boolean) => {
    const next = new Set(picked);
    names.forEach((n) => (on ? next.add(n) : next.delete(n)));
    setPicked(next);
  };

  return (
    <div>
      <p className="mb-3 text-sm text-muted">
        {bottom
          ? "Everyone starts from User. Turn on what every account can do; higher groups can add to it or take it away."
          : "✓ allows, ✗ denies, and / inherits from the groups below this one. This group's setting beats any group below it."}
      </p>
      <div className="relative mb-4">
        <Search className="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-subtle" />
        <Input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search permissions" className="pl-9" aria-label="Search permissions" />
      </div>

      {picked.size > 0 && (
        <div className="sticky top-2 z-10 mb-3 flex flex-wrap items-center gap-2 rounded-xl border border-accent/30 bg-surface-1/95 px-3 py-2 text-sm shadow-card backdrop-blur">
          <span className="mr-auto text-muted">{picked.size} selected</span>
          <Button size="sm" variant="secondary" onClick={() => set([...picked], "allow")}><Check className="text-success" /> Allow</Button>
          {!bottom && <Button size="sm" variant="secondary" onClick={() => set([...picked], "inherit")}><Slash /> Inherit</Button>}
          <Button size="sm" variant="secondary" onClick={() => set([...picked], bottom ? "inherit" : "deny")}><X className="text-destructive" /> {bottom ? "Turn off" : "Deny"}</Button>
          <Button size="sm" variant="ghost" onClick={() => setPicked(new Set())}>Clear</Button>
        </div>
      )}
      {picked.size === 0 && visible.length > 0 && (
        <div className="mb-3 flex justify-end">
          <button type="button" className="text-xs text-muted underline-offset-4 hover:text-foreground hover:underline" onClick={() => togglePick(visible, true)}>
            Select all{q ? " shown" : ""}
          </button>
        </div>
      )}

      <div className="space-y-5">
        {areas.map((a) => {
          const names = a.perms.map((p) => p.name);
          const all = names.every((n) => picked.has(n));
          return (
            <div key={a.id}>
              <label className="mb-1.5 flex cursor-pointer items-center gap-2 text-xs font-semibold uppercase tracking-wider text-subtle">
                <input type="checkbox" className="h-3.5 w-3.5 accent-[var(--sd-accent)]" checked={all} onChange={(e) => togglePick(names, e.target.checked)} aria-label={`Select all in ${a.label}`} />
                {a.label}
              </label>
              <ul className="divide-y divide-border rounded-xl border border-border">
                {a.perms.map((p) => {
                  const rule: Rule = rules[p.name] || "inherit";
                  const inh = inheritedFrom(groups, index, p.name);
                  return (
                    <li key={p.name} className={cn("flex items-center gap-3 px-3 py-2.5", picked.has(p.name) && "bg-accent/5")}>
                      <input
                        type="checkbox"
                        className="h-4 w-4 shrink-0 cursor-pointer accent-[var(--sd-accent)]"
                        checked={picked.has(p.name)}
                        onChange={(e) => togglePick([p.name], e.target.checked)}
                        aria-label={`Select ${p.label}`}
                      />
                      <span className="min-w-0 flex-1">
                        <span className="block text-sm font-medium">{p.label}</span>
                        <span className="block text-xs text-subtle">{p.help}</span>
                        {rule === "inherit" && !bottom && (
                          <span className={cn("mt-0.5 block text-xs", inh.allowed ? "text-success" : "text-muted")}>
                            {inh.from ? `${inh.allowed ? "Allowed" : "Denied"} by ${inh.from}` : "Off: nothing below allows it"}
                          </span>
                        )}
                      </span>
                      <TriState value={rule} onChange={(v) => set([p.name], v)} twoWay={bottom} label={p.label} />
                    </li>
                  );
                })}
              </ul>
            </div>
          );
        })}
        {libsShown.length > 0 && (
          <div>
            <label className="mb-1.5 flex cursor-pointer items-center gap-2 text-xs font-semibold uppercase tracking-wider text-subtle">
              <input type="checkbox" className="h-3.5 w-3.5 accent-[var(--sd-accent)]" checked={libKeys.every((k) => picked.has(k))} onChange={(e) => togglePick(libKeys, e.target.checked)} aria-label="Select all library access" />
              Library access
            </label>
            <ul className="divide-y divide-border rounded-xl border border-border">
              {libsShown.map((l) => {
                const keys = LIB_ACTIONS.map((a) => libKey(l.id, a.id));
                return (
                  <li key={l.id} className={cn("flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-2.5", keys.some((k) => picked.has(k)) && "bg-accent/5")}>
                    <input
                      type="checkbox"
                      className="h-4 w-4 shrink-0 cursor-pointer accent-[var(--sd-accent)]"
                      checked={keys.every((k) => picked.has(k))}
                      onChange={(e) => togglePick(keys, e.target.checked)}
                      aria-label={`Select ${l.name}`}
                    />
                    <span className="min-w-[8rem] flex-1 text-sm font-medium">{l.name}</span>
                    <span className="flex flex-wrap gap-3">
                      {LIB_ACTIONS.map((a) => {
                        const k = libKey(l.id, a.id);
                        const rule: Rule = rules[k] || "inherit";
                        const inh = inheritedFrom(groups, index, k);
                        return (
                          <span key={a.id} className="flex flex-col items-center gap-0.5" title={a.help}>
                            <span className="text-[11px] font-medium text-muted">{a.label}</span>
                            <TriState value={rule} onChange={(v) => set([k], v)} twoWay={bottom} label={`${a.label} ${l.name}`} />
                            {rule === "inherit" && !bottom && (
                              <span className={cn("text-[10px]", inh.allowed ? "text-success" : "text-subtle")}>{inh.from ? `${inh.allowed ? "On" : "Off"} via ${inh.from}` : "Off"}</span>
                            )}
                          </span>
                        );
                      })}
                    </span>
                  </li>
                );
              })}
            </ul>
            <p className="mt-1.5 text-xs text-subtle">Administrators can use every library. Access given to one person, on their page under Users, adds to this.</p>
          </div>
        )}
        {!areas.length && !libsShown.length && <p className="text-sm text-muted">No permissions match.</p>}
      </div>
    </div>
  );
}

/** Discord-style ✗ / ✓ switch. twoWay hides inherit (User has nothing below). */
export function TriState({ value, onChange, twoWay, label }: { value: Rule; onChange: (v: Rule) => void; twoWay?: boolean; label: string }) {
  const shown: Rule = twoWay && value !== "allow" ? "deny" : value;
  const opts: { v: Rule; icon: typeof X; name: string; on: string }[] = [
    { v: "deny", icon: X, name: twoWay ? "Off" : "Deny", on: "bg-destructive text-white" },
    ...(twoWay ? [] : [{ v: "inherit" as Rule, icon: Slash, name: "Inherit", on: "bg-surface-3 text-foreground" }]),
    { v: "allow", icon: Check, name: "Allow", on: "bg-success text-white" }
  ];
  return (
    <div role="radiogroup" aria-label={label} className="flex shrink-0 overflow-hidden rounded-lg border border-border">
      {opts.map((o) => (
        <button
          key={o.v}
          type="button"
          role="radio"
          aria-checked={shown === o.v}
          aria-label={o.name}
          title={o.name}
          onClick={() => onChange(twoWay && o.v === "deny" ? "inherit" : o.v)}
          className={cn("grid h-8 w-9 place-items-center transition", shown === o.v ? o.on : "text-subtle hover:bg-surface-2 hover:text-foreground")}
        >
          <o.icon className="h-4 w-4" />
        </button>
      ))}
    </div>
  );
}

function Members({
  group,
  users,
  members,
  busy,
  run
}: {
  group: GroupRow;
  users: AdminUserRow[];
  members: AdminUserRow[];
  busy: boolean;
  run: (fn: () => Promise<unknown>, ok: string, fail: string) => Promise<boolean>;
}) {
  const others = users.filter((u) => !(u.roles || []).includes(group.name));
  return (
    <div>
      {others.length > 0 && (
        <div className="mb-3 max-w-sm">
          <Select
            value=""
            placeholder="Add a person"
            onValueChange={(uid) => {
              const u = users.find((x) => x.id === uid);
              if (u) void run(() => api.post(`/api/v1/admin/roles/${group.id}/members`, { user_ids: [uid] }), `${userLabel(u)} added`, "Could not add member");
            }}
            options={others.map((u) => ({ value: u.id, label: userLabel(u) }))}
          />
        </div>
      )}
      {members.length ? (
        <ul className="divide-y divide-border rounded-xl border border-border">
          {members.map((u) => {
            const top = (u.roles || [])[0];
            return (
              <li key={u.id} className="flex items-center gap-3 px-3 py-2">
                <Avatar name={userLabel(u)} className="h-7 w-7 text-[10px]" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm font-medium">{userLabel(u)}</span>
                  <span className="block truncate text-xs text-subtle">
                    {u.username}
                    {top && top !== group.name && ` · ${top} decides (higher)`}
                  </span>
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  disabled={busy}
                  onClick={() => void run(() => api.del(`/api/v1/admin/roles/${group.id}/members`, { user_ids: [u.id] }), `${userLabel(u)} removed`, "Could not remove member")}
                >
                  Remove
                </Button>
              </li>
            );
          })}
        </ul>
      ) : (
        <p className="text-sm text-muted">Nobody is in this group yet.</p>
      )}
    </div>
  );
}

function CreateGroupDialog({ open, onOpenChange, onCreated }: { open: boolean; onOpenChange: (v: boolean) => void; onCreated: (id?: string) => void }) {
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [busy, setBusy] = useState(false);
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent title="New group">
        <form
          className="space-y-4"
          onSubmit={async (e) => {
            e.preventDefault();
            setBusy(true);
            try {
              const r = await api.post<{ id?: string }>("/api/v1/admin/roles", { name, description: desc });
              toast.success(`${name} created`);
              setName("");
              setDesc("");
              onOpenChange(false);
              onCreated(r?.id);
            } catch (err) {
              toast.error(errorMessage(err, "Could not create group"));
            } finally {
              setBusy(false);
            }
          }}
        >
          <Field label="Name"><Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Family" required /></Field>
          <Field label="Description" hint="Optional. New groups go just above User and inherit everything until you change them.">
            <Input value={desc} onChange={(e) => setDesc(e.target.value)} />
          </Field>
          <div className="flex justify-end"><Button type="submit" disabled={busy}>Create group</Button></div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// --- JSON export / import ---

const JSON_EXAMPLE = `{
  "order": ["Moderators", "Uploaders"],
  "groups": [
    {
      "name": "Moderators",
      "description": "Keep the library tidy",
      "rules": { "tracks.delete": "allow", "library.upload": "allow" },
      "libraries": { "Music": { "read": "allow", "stream": "allow", "write": "allow" } }
    },
    { "name": "User", "rules": { "share.create": "deny" } }
  ]
}`;

function JsonDialog({ open, onOpenChange, onApplied, libraryName }: { open: boolean; onOpenChange: (v: boolean) => void; onApplied: () => Promise<void>; libraryName?: string }) {
  const [text, setText] = useState("");
  const [preview, setPreview] = useState<{ text: string; changes: string[] } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!open) return;
    setPreview(null);
    setError("");
  }, [open]);

  const parse = (): unknown | null => {
    try {
      return JSON.parse(text);
    } catch (e) {
      setError(`Not valid JSON: ${e instanceof Error ? e.message : String(e)}`);
      return null;
    }
  };
  const send = async (dry: boolean) => {
    const body = parse();
    if (!body) return;
    setBusy(true);
    setError("");
    try {
      const r = await api.post<{ changes: string[] }>(`/api/v1/admin/roles/import${dry ? "?dry_run=1" : ""}`, body);
      if (dry) setPreview({ text, changes: r.changes || [] });
      else {
        toast.success(r.changes?.length ? `Applied ${r.changes.length} ${r.changes.length === 1 ? "change" : "changes"}` : "Nothing to change");
        await onApplied();
        onOpenChange(false);
        setText("");
      }
    } catch (e) {
      setPreview(null);
      setError(errorMessage(e, "Could not read that file"));
    } finally {
      setBusy(false);
    }
  };
  const loadCurrent = async () => {
    try {
      const r = await api.get("/api/v1/admin/roles/export");
      setText(JSON.stringify(r, null, 2));
      setPreview(null);
      setError("");
    } catch (e) {
      toast.error(errorMessage(e, "Could not export groups"));
    }
  };
  const ready = preview && preview.text === text;

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent title="Groups as JSON" className="w-[min(720px,calc(100vw-2rem))]">
        <div className="space-y-3">
          <p className="text-sm text-muted">
            Paste changes to apply many at once, or load the current setup to copy or edit. Rules are <code>allow</code>, <code>deny</code> or <code>inherit</code>. Groups that don't exist are
            created. <code>order</code> lists groups highest first. <code>libraries</code> sets library access by library name, with <code>read</code>, <code>stream</code> and <code>write</code>. <code>members</code> replaces a group's members; <code>add_members</code> and <code>remove_members</code> change them. Only what you
            list changes, unless a group has <code>"replace_rules": true</code>.
          </p>
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="secondary" onClick={() => void loadCurrent()}>Load current groups</Button>
            <Button size="sm" variant="ghost" onClick={() => { setText(libraryName ? JSON_EXAMPLE.replace('"Music"', JSON.stringify(libraryName)) : JSON_EXAMPLE.replace(/,\n\s*"libraries".*\n/, "\n")); setPreview(null); setError(""); }}>Show an example</Button>
            {text && (
              <Button size="sm" variant="ghost" onClick={() => void navigator.clipboard.writeText(text).then(() => toast.success("Copied"), () => toast.error("Could not copy"))}>
                Copy
              </Button>
            )}
          </div>
          <Textarea
            value={text}
            onChange={(e) => setText(e.target.value)}
            spellCheck={false}
            placeholder='{ "groups": [ { "name": "Uploaders", "rules": { "library.upload": "allow" } } ] }'
            className="h-72 font-mono text-xs"
            aria-label="Groups JSON"
          />
          {error && <p className="whitespace-pre-wrap text-sm text-destructive">{error}</p>}
          {ready && (
            <div className="rounded-xl border border-border bg-surface-2/50 p-3">
              <div className="mb-1 text-sm font-semibold">{preview.changes.length ? `${preview.changes.length} ${preview.changes.length === 1 ? "change" : "changes"}` : "Nothing would change"}</div>
              {!!preview.changes.length && (
                <ul className="max-h-48 space-y-0.5 overflow-auto font-mono text-xs text-muted scrollbar-thin">
                  {preview.changes.map((c, i) => (
                    <li key={i}>{c}</li>
                  ))}
                </ul>
              )}
            </div>
          )}
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => onOpenChange(false)} disabled={busy}>Close</Button>
            <Button variant="secondary" disabled={busy || !text.trim()} onClick={() => void send(true)}>Preview changes</Button>
            <Button disabled={busy || !ready || !preview?.changes.length} onClick={() => void send(false)}>Apply</Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}

// --- Discord links (unchanged behaviour) ---

function DiscordLinks({ group, guilds, busy, run, onChanged }: { group: GroupRow; guilds: DiscordGuild[]; busy: boolean; run: (fn: () => Promise<unknown>, ok: string, fail: string) => Promise<boolean>; onChanged: () => Promise<void> }) {
  const links = group.discord_links || [];
  const [guildId, setGuildId] = useState("");
  const [roleId, setRoleId] = useState("");
  useEffect(() => {
    setGuildId(guilds[0]?.id || "");
    setRoleId("");
  }, [group.id, guilds]);
  const put = (next: DiscordLink[], ok: string) => run(() => api.put(`/api/v1/admin/roles/${group.id}/discord`, { links: next }), ok, "Could not update Discord link");

  return (
    <DrawerSection
      title="Discord role"
      description="People with this Discord role join the group when they sign in with Discord or when you sync."
      actions={
        links.length > 0 && (
          <Button
            size="sm"
            variant="ghost"
            disabled={busy}
            onClick={async () => {
              try {
                const r = await api.post<{ synced: number; discord: boolean; error?: string }>("/api/v1/admin/roles/sync-discord");
                if (!r.discord) toast.message(r.error || "Discord unavailable, groups unchanged");
                else toast.success(r.synced ? `Added ${r.synced} ${r.synced === 1 ? "person" : "people"}` : "Already in sync");
                await onChanged();
              } catch (e) {
                toast.error(errorMessage(e, "Sync failed"));
              }
            }}
          >
            <RefreshCcw /> Sync now
          </Button>
        )
      }
    >
      {links.length > 0 && (
        <div className="mb-3 flex flex-wrap gap-1.5">
          {links.map((l) => (
            <LinkChip key={`${l.guild_id}:${l.discord_role_id}`} link={l} guilds={guilds} onRemove={busy ? undefined : () => void put(links.filter((x) => x !== l), "Discord role unlinked")} />
          ))}
        </div>
      )}
      <div className="grid gap-2 sm:grid-cols-[1fr_1fr_auto]">
        <DiscordServerSelect value={guildId} onChange={(v) => { setGuildId(v); setRoleId(""); }} guilds={guilds} />
        <DiscordRolePicker guildId={guildId} value={roleId} onChange={setRoleId} />
        <Button
          variant="secondary"
          disabled={busy || !guildId || !roleId}
          onClick={() => {
            if (links.some((l) => l.guild_id === guildId && l.discord_role_id === roleId)) return;
            void put([...links, { guild_id: guildId, discord_role_id: roleId }], "Discord role linked").then((ok) => { if (ok) setRoleId(""); });
          }}
        >
          <Link2 /> Link
        </Button>
      </div>
      {!guilds.length && <p className="mt-2 text-xs text-subtle">Invite the SoundDock bot to your server to pick it from a list.</p>}
    </DrawerSection>
  );
}

function LinkChip({ link, guilds, onRemove }: { link: DiscordLink; guilds: DiscordGuild[]; onRemove?: () => void }) {
  const roleName = useDiscordRoleName(link.guild_id, link.discord_role_id);
  const server = guilds.find((g) => g.id === link.guild_id)?.name || link.guild_id || "Any server";
  return (
    <Chip tone="accent" onRemove={onRemove} removeLabel="Unlink Discord role">
      {roleName ? `@${roleName}` : link.discord_role_id} in {server}
    </Chip>
  );
}

export { permissionLabel };
