import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { create } from "zustand";
import { toast } from "sonner";
import { Check, Copy } from "lucide-react";
import { api } from "@/lib/api";
import { isLibraryTrackId } from "@/lib/utils";
import { Dialog, DialogContent } from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Field } from "@/components/ui/field";
import { Select } from "@/components/ui/select";
import type { ShareLink } from "@/types/api";

export type ShareTarget = { track_ids?: string[]; album_id?: string; playlist_id?: string; label: string };

type ShareState = { target: ShareTarget | null; open: (t: ShareTarget) => void; close: () => void };

/** App-wide "Share" dialog, so any menu or page can open it. */
export const useShareDialog = create<ShareState>((set) => ({
  target: null,
  open: (target) => set({ target }),
  close: () => set({ target: null })
}));

/** Opens the share dialog for songs; songs not yet in the library are left out. */
export function shareTracks(ids: string[], label: string) {
  const lib = ids.filter((id) => isLibraryTrackId(id));
  if (!lib.length) {
    toast.message("Play or queue it first so it lands in the library");
    return;
  }
  useShareDialog.getState().open({ track_ids: lib, label });
}

export const EXPIRY_OPTIONS = [
  { value: "forever", label: "Never expires" },
  { value: "3600", label: "1 hour" },
  { value: "86400", label: "24 hours" },
  { value: "604800", label: "7 days" },
  { value: "2592000", label: "30 days" },
  { value: "date", label: "Until a date" }
];

/** The request body for an expiry choice, or an error message. */
export function expiryBody(choice: string, date: string): Record<string, unknown> | string {
  if (choice === "forever") return { permanent: true };
  if (choice === "date") {
    const t = new Date(date);
    if (!date || Number.isNaN(t.getTime())) return "Pick a date and time";
    if (t.getTime() <= Date.now() + 60_000) return "Pick a time in the future";
    return { expires_at: t.toISOString() };
  }
  return { expires_in_seconds: Number(choice) };
}

export function shareUrl(s: Pick<ShareLink, "path">) {
  return window.location.origin + s.path;
}

export async function copyShareLink(s: Pick<ShareLink, "path">) {
  try {
    await navigator.clipboard.writeText(shareUrl(s));
    toast.success("Link copied");
  } catch {
    toast.error("Could not copy. Select the link and copy it yourself.");
  }
}

/** Mount once (AppShell). */
export function ShareHost() {
  const target = useShareDialog((s) => s.target);
  const close = useShareDialog((s) => s.close);
  return (
    <Dialog open={!!target} onOpenChange={(v) => !v && close()}>
      <DialogContent title="Share">{target && <ShareForm key={JSON.stringify(target)} target={target} onDone={close} />}</DialogContent>
    </Dialog>
  );
}

function ShareForm({ target, onDone }: { target: ShareTarget; onDone: () => void }) {
  const qc = useQueryClient();
  const [expiry, setExpiry] = useState("forever");
  const [date, setDate] = useState("");
  const [title, setTitle] = useState("");
  const [busy, setBusy] = useState(false);
  const [made, setMade] = useState<ShareLink | null>(null);
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const t = window.setTimeout(() => setCopied(false), 1500);
    return () => window.clearTimeout(t);
  }, [copied]);

  if (made) {
    return (
      <div className="space-y-4">
        <p className="text-sm text-muted">
          Anyone with this link can listen to {made.track_count === 1 ? "this song" : `these ${made.track_count} songs`} without signing in, and nothing else.
          {made.expires_at ? ` It stops working on ${new Date(made.expires_at).toLocaleString()}.` : " It works until you turn it off."}
        </p>
        <div className="flex gap-2">
          <Input readOnly value={shareUrl(made)} onFocus={(e) => e.currentTarget.select()} aria-label="Share link" />
          <Button
            type="button"
            onClick={() => {
              void copyShareLink(made);
              setCopied(true);
            }}
          >
            {copied ? <Check /> : <Copy />}
            {copied ? "Copied" : "Copy"}
          </Button>
        </div>
        <div className="flex items-center justify-between gap-2">
          <Link to="/profile/shares" onClick={onDone} className="text-sm text-muted underline-offset-4 hover:text-foreground hover:underline">
            See views and manage links
          </Link>
          <Button type="button" variant="ghost" onClick={onDone}>
            Done
          </Button>
        </div>
      </div>
    );
  }

  const submit = async () => {
    const exp = expiryBody(expiry, date);
    if (typeof exp === "string") {
      toast.error(exp);
      return;
    }
    setBusy(true);
    try {
      const body = { track_ids: target.track_ids, album_id: target.album_id, playlist_id: target.playlist_id, title: title.trim() || undefined, ...exp };
      const res = await api.post<ShareLink>("/api/v1/shares", body);
      setMade(res);
      void qc.invalidateQueries({ queryKey: ["shares"] });
      if (target.track_ids && res.track_count < target.track_ids.length) {
        const n = target.track_ids.length - res.track_count;
        toast.message(`${n === 1 ? "1 song was" : `${n} songs were`} left out because you can't play ${n === 1 ? "it" : "them"}`);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create the link");
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <p className="text-sm text-muted">
        Make a link to <span className="font-medium text-foreground">{target.label}</span>. People who open it can play it in a simple player without an account. They
        can't browse or play anything else.
      </p>
      <Field label="Link works for">
        <Select value={expiry} onValueChange={setExpiry} options={EXPIRY_OPTIONS} />
      </Field>
      {expiry === "date" && (
        <Field label="Stops working at">
          <Input type="datetime-local" value={date} onChange={(e) => setDate(e.target.value)} />
        </Field>
      )}
      <Field label="Title" hint="Shown on the link page. Leave empty to use the song, album or playlist name.">
        <Input value={title} maxLength={200} placeholder={target.label} onChange={(e) => setTitle(e.target.value)} />
      </Field>
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" onClick={onDone} disabled={busy}>
          Cancel
        </Button>
        <Button type="submit" disabled={busy}>
          {busy ? "Creating…" : "Create link"}
        </Button>
      </div>
    </form>
  );
}
