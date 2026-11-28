import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Clock, Copy, ExternalLink, Eye, Link2, Pencil, Play, Power } from "lucide-react";
import { api } from "@/lib/api";
import { cn, relativeTime } from "@/lib/utils";
import { PageHeader } from "@/components/ui/empty";
import { Badge, Skeleton } from "@/components/ui/misc";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent } from "@/components/ui/dialog";
import { Field } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Select } from "@/components/ui/select";
import { ConfirmDialog } from "@/components/ui/alert-dialog";
import { RowMenu } from "@/features/admin/adminUi";
import type { ShareLink } from "@/types/api";
import { copyShareLink, EXPIRY_OPTIONS, expiryBody, shareUrl } from "./ShareDialog";

const kindLabel: Record<ShareLink["kind"], string> = { track: "Song", tracks: "Songs", album: "Album", playlist: "Playlist" };
type Filter = "active" | "all";

/** Share links with their views and plays: your own, or everyone's for admins. */
export function ShareLinksPage({ admin }: { admin?: boolean }) {
  const qc = useQueryClient();
  const key = ["shares", admin ? "all" : "mine"];
  const q = useQuery({ queryKey: key, queryFn: () => api.get<{ items: ShareLink[] }>(admin ? "/api/v1/admin/shares" : "/api/v1/shares") });
  const [filter, setFilter] = useState<Filter>("active");
  const [editing, setEditing] = useState<ShareLink | null>(null);
  const [revoking, setRevoking] = useState<ShareLink | null>(null);
  const all = q.data?.items || [];
  const items = filter === "active" ? all.filter((s) => s.status === "active") : all;
  const active = all.filter((s) => s.status === "active");
  const views = active.reduce((n, s) => n + s.view_count, 0);
  const plays = active.reduce((n, s) => n + s.play_count, 0);
  const refresh = () => void qc.invalidateQueries({ queryKey: ["shares"] });

  const revoke = async (s: ShareLink) => {
    try {
      await api.del(`/api/v1/shares/${s.id}`);
      toast.success("Link turned off");
      refresh();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not turn off the link");
    }
  };

  return (
    <div>
      <PageHeader
        title={admin ? "Share links" : "Your share links"}
        description={
          admin
            ? "Every public link people have made. Turning one off stops it at once for everyone who has it."
            : "Links anyone can open to listen without an account. Make one from any song, album or playlist with Share."
        }
      />
      <div className="mb-5 flex flex-wrap items-center gap-x-6 gap-y-2 text-sm">
        <span>
          <span className="font-semibold tabular-nums">{active.length}</span> <span className="text-muted">active</span>
        </span>
        <span>
          <span className="font-semibold tabular-nums">{views}</span> <span className="text-muted">views</span>
        </span>
        <span>
          <span className="font-semibold tabular-nums">{plays}</span> <span className="text-muted">plays</span>
        </span>
        <div className="ml-auto flex rounded-full bg-surface-2 p-0.5 text-xs">
          {(["active", "all"] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setFilter(f)}
              className={cn("rounded-full px-3 py-1 font-medium transition", filter === f ? "bg-surface-1 text-foreground shadow-sm" : "text-muted hover:text-foreground")}
            >
              {f === "active" ? "Active" : "All"}
            </button>
          ))}
        </div>
      </div>

      {q.isLoading && <Skeleton className="h-40 w-full rounded-xl" />}
      {q.isError && <p className="text-sm text-destructive">Could not load share links.</p>}
      {q.data && !items.length && (
        <div className="rounded-xl border border-dashed border-border px-6 py-12 text-center">
          <Link2 className="mx-auto mb-3 h-8 w-8 text-muted" />
          <p className="text-sm text-muted">{filter === "active" && all.length ? "No active links." : "No share links yet."}</p>
        </div>
      )}
      {!!items.length && (
        <ul className="divide-y divide-border overflow-hidden rounded-xl border border-border bg-surface-1">
          {items.map((s) => (
            <li key={s.id} className="flex items-center gap-3 px-4 py-3">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className={cn("truncate font-medium", s.status !== "active" && "text-muted")}>{s.title}</span>
                  <span className="text-xs text-muted">
                    {kindLabel[s.kind]}
                    {s.kind !== "track" && ` · ${s.track_count} songs`}
                  </span>
                  {s.status === "expired" && <Badge tone="warning">Expired</Badge>}
                  {s.status === "revoked" && <Badge tone="danger">Turned off</Badge>}
                </div>
                <div className="mt-1 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
                  <span className="inline-flex items-center gap-1" title={s.last_viewed_at ? `Last opened ${new Date(s.last_viewed_at).toLocaleString()}` : undefined}>
                    <Eye className="h-3.5 w-3.5" />
                    {s.view_count} {s.view_count === 1 ? "view" : "views"}
                  </span>
                  <span className="inline-flex items-center gap-1" title={s.last_played_at ? `Last played ${new Date(s.last_played_at).toLocaleString()}` : undefined}>
                    <Play className="h-3.5 w-3.5" />
                    {s.play_count} {s.play_count === 1 ? "play" : "plays"}
                  </span>
                  <span className="inline-flex items-center gap-1">
                    <Clock className="h-3.5 w-3.5" />
                    {s.status === "revoked"
                      ? `Turned off ${relativeTime(s.revoked_at)}`
                      : s.expires_at
                        ? `${s.status === "expired" ? "Expired" : "Expires"} ${new Date(s.expires_at).toLocaleString()}`
                        : "Never expires"}
                  </span>
                  <span>
                    Made {relativeTime(s.created_at)}
                    {admin && ` by ${s.created_by_name}`}
                  </span>
                </div>
              </div>
              {s.status === "active" && (
                <Button size="sm" variant="secondary" onClick={() => void copyShareLink(s)}>
                  <Copy />
                  <span className="hidden sm:inline">Copy link</span>
                </Button>
              )}
              <RowMenu
                actions={[
                  ...(s.status === "active" ? [{ label: "Open link", icon: ExternalLink, onSelect: () => window.open(shareUrl(s), "_blank", "noopener,noreferrer") }] : []),
                  ...(s.status !== "revoked" ? [{ label: "Change expiry or title", icon: Pencil, onSelect: () => setEditing(s) }] : []),
                  ...(s.status !== "revoked" ? [{ label: "Turn off link", icon: Power, destructive: true, separatorBefore: true, onSelect: () => setRevoking(s) }] : [])
                ]}
              />
            </li>
          ))}
        </ul>
      )}

      <EditShare share={editing} onClose={() => setEditing(null)} onSaved={refresh} />
      <ConfirmDialog
        open={!!revoking}
        onOpenChange={(v) => !v && setRevoking(null)}
        title="Turn off this link?"
        description="Anyone who has it will no longer be able to listen. This can't be undone, but you can make a new link."
        confirmLabel="Turn off"
        destructive
        onConfirm={() => {
          if (revoking) void revoke(revoking);
          setRevoking(null);
        }}
      />
    </div>
  );
}

function EditShare({ share, onClose, onSaved }: { share: ShareLink | null; onClose: () => void; onSaved: () => void }) {
  return (
    <Dialog open={!!share} onOpenChange={(v) => !v && onClose()}>
      <DialogContent title="Edit share link">{share && <EditForm key={share.id} share={share} onClose={onClose} onSaved={onSaved} />}</DialogContent>
    </Dialog>
  );
}

function EditForm({ share, onClose, onSaved }: { share: ShareLink; onClose: () => void; onSaved: () => void }) {
  const [expiry, setExpiry] = useState(share.expires_at ? "keep" : "forever");
  const [date, setDate] = useState("");
  const [title, setTitle] = useState(share.title);
  const [busy, setBusy] = useState(false);
  const options = share.expires_at ? [{ value: "keep", label: `Keep: ${new Date(share.expires_at).toLocaleString()}` }, ...EXPIRY_OPTIONS] : EXPIRY_OPTIONS;
  const save = async () => {
    const body: Record<string, unknown> = {};
    if (expiry !== "keep" && !(expiry === "forever" && !share.expires_at)) {
      const exp = expiryBody(expiry, date);
      if (typeof exp === "string") {
        toast.error(exp);
        return;
      }
      Object.assign(body, exp);
    }
    if (title.trim() !== share.title) body.title = title.trim();
    if (!Object.keys(body).length) {
      onClose();
      return;
    }
    setBusy(true);
    try {
      await api.patch(`/api/v1/shares/${share.id}`, body);
      toast.success("Saved");
      onSaved();
      onClose();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save");
    } finally {
      setBusy(false);
    }
  };
  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        void save();
      }}
    >
      <Field label="Title">
        <Input value={title} maxLength={200} onChange={(e) => setTitle(e.target.value)} />
      </Field>
      <Field label="Link works for" hint={share.status === "expired" ? "Pick a new time to bring this link back." : "Counted from now."}>
        <Select value={expiry} onValueChange={setExpiry} options={options} />
      </Field>
      {expiry === "date" && (
        <Field label="Stops working at">
          <Input type="datetime-local" value={date} onChange={(e) => setDate(e.target.value)} />
        </Field>
      )}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" onClick={onClose} disabled={busy}>
          Cancel
        </Button>
        <Button type="submit" disabled={busy || !title.trim()}>
          {busy ? "Saving…" : "Save"}
        </Button>
      </div>
    </form>
  );
}
