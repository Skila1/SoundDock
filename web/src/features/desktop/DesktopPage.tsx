import { useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, Download, Laptop, ShieldAlert } from "lucide-react";
import { toast } from "sonner";
import { api } from "@/lib/api";
import { Button } from "@/components/ui/button";
import { PageHeader } from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/misc";

type Build = { id: string; label: string; filename: string };
type Builds = { builds: Build[]; allowed: boolean; server: string };
type Pairing = { code: string; device_name: string; approved: boolean; allowed: boolean };

/** Download SoundDock Desktop, and approve its sign-in codes. */
export function DesktopPage() {
  const [params, setParams] = useSearchParams();
  const code = (params.get("code") || "").toUpperCase();
  const builds = useQuery({ queryKey: ["desktop-builds"], queryFn: () => api.get<Builds>("/api/v1/desktop/builds") });
  const guess = guessBuild();

  return (
    <div className="mx-auto max-w-2xl">
      <PageHeader
        title="SoundDock Desktop"
        description="DJ from Spotify: whatever you play in Spotify on your computer plays in SoundDock, in your party, your Discord channel or your own player. Spotify is muted while it does, and songs SoundDock doesn't have yet are found and added the usual way."
      />
      {code && <Approve code={code} onDone={() => setParams({}, { replace: true })} />}

      <section className="rounded-2xl border border-border bg-surface-1 p-5 shadow-sm">
        <h2 className="mb-1 flex items-center gap-2 font-semibold"><Laptop className="h-4 w-4" /> Download</h2>
        <p className="mb-4 text-sm text-muted">
          Each download is made for this server{builds.data?.server ? ` (${builds.data.server})` : ""} and always connects to it.
        </p>
        {builds.isLoading && <Skeleton className="h-10 w-full rounded-xl" />}
        {builds.data && !builds.data.allowed && (
          <p className="flex items-start gap-2 rounded-xl bg-surface-2/60 px-3 py-2 text-sm text-muted">
            <ShieldAlert className="mt-0.5 h-4 w-4 shrink-0 text-warning" />
            Your groups don't include DJ from Spotify yet. Ask an administrator to add you to Uploaders or another group that has it.
          </p>
        )}
        {builds.data?.allowed && !builds.data.builds.length && <p className="text-sm text-muted">This server was built without SoundDock Desktop.</p>}
        {builds.data?.allowed && (
          <div className="flex flex-wrap gap-2">
            {[...builds.data.builds]
              .sort((a, b) => Number(b.id === guess) - Number(a.id === guess))
              .map((b) => (
                <Button key={b.id} variant={b.id === guess ? "default" : "secondary"} onClick={() => (window.location.href = `/api/v1/desktop/builds/${b.id}`)}>
                  <Download /> {b.label}
                </Button>
              ))}
          </div>
        )}
      </section>

      <section className="mt-4 rounded-2xl border border-border bg-surface-1 p-5 text-sm shadow-sm">
        <h2 className="mb-2 font-semibold">How it works</h2>
        <ol className="list-decimal space-y-1.5 pl-5 text-muted">
          <li>Open SoundDock Desktop and choose Sign in. Approve the code it shows on the page that opens.</li>
          <li>Turn on DJ from Spotify, then play anything in the Spotify app.</li>
          <li>Join a party or a Discord voice channel first if you want others to hear it; otherwise it plays in your own SoundDock player.</li>
          <li>Only one person DJs at a time. Someone in a higher group can take over; others wait until the DJ stops.</li>
        </ol>
        <h3 className="mb-1 mt-4 font-semibold">First launch</h3>
        <ul className="list-disc space-y-1.5 pl-5 text-muted">
          <li>Windows may say it protected your PC because the app isn't signed. Choose More info, then Run anyway.</li>
          <li>On a Mac, unzip it, then right-click SoundDock Desktop and choose Open. Allow it to control Spotify when asked.</li>
          <li>On Linux, install playerctl so it can see what Spotify is playing.</li>
        </ul>
      </section>
    </div>
  );
}

function Approve({ code, onDone }: { code: string; onDone: () => void }) {
  const q = useQuery({ queryKey: ["desktop-pair", code], queryFn: () => api.get<Pairing>(`/api/v1/me/desktop/pair/${encodeURIComponent(code)}`), retry: false });
  const [done, setDone] = useState<"approved" | "denied" | null>(null);
  const [busy, setBusy] = useState(false);
  const decide = async (approve: boolean) => {
    setBusy(true);
    try {
      if (approve) await api.post(`/api/v1/me/desktop/pair/${encodeURIComponent(code)}`);
      else await api.del(`/api/v1/me/desktop/pair/${encodeURIComponent(code)}`);
      setDone(approve ? "approved" : "denied");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not sign in");
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="mb-4 rounded-2xl border border-accent/40 bg-surface-1 p-5 shadow-card">
      {done === "approved" ? (
        <p className="flex items-center gap-2"><CheckCircle2 className="h-5 w-5 text-success" /> Signed in. You can go back to SoundDock Desktop.</p>
      ) : done === "denied" ? (
        <p className="text-muted">Turned down. Nothing was signed in.</p>
      ) : q.isError ? (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-muted">The code {code} has expired or was already used. Choose Sign in in SoundDock Desktop again.</p>
          <Button variant="ghost" onClick={onDone}>Dismiss</Button>
        </div>
      ) : !q.data ? (
        <Skeleton className="h-16 w-full rounded-xl" />
      ) : !q.data.allowed ? (
        <p className="text-muted">Your groups don't include DJ from Spotify, so SoundDock Desktop can't sign in as you.</p>
      ) : (
        <>
          <h2 className="font-semibold">Sign in to SoundDock Desktop{q.data.device_name ? ` on ${q.data.device_name}` : ""}?</h2>
          <p className="mt-1 text-sm text-muted">
            Only approve if you just chose Sign in on your own computer and it shows this code. It will be able to see the library and control what plays when you DJ.
          </p>
          <div className="my-3 font-mono text-2xl font-semibold tracking-[0.15em]">{code}</div>
          <div className="flex gap-2">
            <Button disabled={busy} onClick={() => void decide(true)}>Approve</Button>
            <Button variant="ghost" disabled={busy} onClick={() => void decide(false)}>Turn down</Button>
          </div>
        </>
      )}
    </section>
  );
}

function guessBuild(): string {
  const ua = navigator.userAgent;
  if (/Windows/i.test(ua)) return "windows-amd64";
  if (/Mac OS X|Macintosh/i.test(ua)) return "darwin-arm64";
  if (/Linux/i.test(ua) && !/Android/i.test(ua)) return "linux-amd64";
  return "";
}
