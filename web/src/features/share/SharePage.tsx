import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useParams } from "react-router-dom";
import { Clock, Music2, Pause, Play, SkipBack, SkipForward, Volume2, VolumeX } from "lucide-react";
import { api } from "@/lib/api";
import { cn, formatDuration } from "@/lib/utils";
import { Slider } from "@/components/ui/slider";
import { Skeleton } from "@/components/ui/misc";

export type PublicShareTrack = { id: string; title: string; artist: string; album: string; duration_ms: number; explicit: boolean };
export type PublicShare = { title: string; kind: string; shared_by: string; expires_at: string | null; created_at: string; tracks: PublicShareTrack[] };

const base = (token: string) => `/api/v1/public/shares/${encodeURIComponent(token)}`;
const coverUrl = (token: string, id: string) => `${base(token)}/tracks/${id}/artwork`;

/**
 * The player anyone with a share link sees. It only talks to the public share
 * endpoints, so it can reach nothing beyond the songs in the link.
 */
export function SharePage() {
  const { token = "" } = useParams();
  const q = useQuery({
    queryKey: ["public-share", token],
    queryFn: () => api.get<PublicShare>(base(token)),
    retry: false,
    refetchOnWindowFocus: false,
    staleTime: Infinity
  });

  useEffect(() => {
    if (!q.data) return;
    document.title = `${q.data.title} · SoundDock`;
    const key = `sd-share-viewed:${token}`;
    try {
      if (sessionStorage.getItem(key)) return;
      sessionStorage.setItem(key, "1");
    } catch {
      /* storage blocked: count anyway */
    }
    void api.post(`${base(token)}/view`).catch(() => undefined);
  }, [q.data, token]);

  return (
    <div className="relative min-h-dvh overflow-x-hidden bg-background text-foreground">
      {q.data && <Backdrop src={coverUrl(token, q.data.tracks[0].id)} />}
      <main className="relative mx-auto flex min-h-dvh w-full max-w-2xl flex-col px-4 py-8 sm:py-12">
        {q.isLoading && <Loading />}
        {q.isError && <Unavailable />}
        {q.data && <Player token={token} share={q.data} />}
        <footer className="mt-auto pt-10 text-center text-xs text-muted">Shared with SoundDock</footer>
      </main>
    </div>
  );
}

function Backdrop({ src }: { src: string }) {
  const [ok, setOk] = useState(true);
  if (!ok) return null;
  return (
    <div aria-hidden className="pointer-events-none absolute inset-0 overflow-hidden">
      <img src={src} alt="" onError={() => setOk(false)} className="h-full w-full scale-125 object-cover opacity-30 blur-3xl" />
      <div className="absolute inset-0 bg-gradient-to-b from-background/40 via-background/80 to-background" />
    </div>
  );
}

function Cover({ src, className }: { src: string; className?: string }) {
  const [ok, setOk] = useState(true);
  useEffect(() => setOk(true), [src]);
  return (
    <div className={cn("grid place-items-center overflow-hidden bg-surface-2 text-muted", className)}>
      {ok ? <img src={src} alt="" onError={() => setOk(false)} className="h-full w-full object-cover" /> : <Music2 className="h-1/3 w-1/3" />}
    </div>
  );
}

function Loading() {
  return (
    <div className="flex flex-col items-center gap-4 pt-6">
      <Skeleton className="aspect-square w-full max-w-xs rounded-2xl" />
      <Skeleton className="h-7 w-56" />
      <Skeleton className="h-4 w-32" />
    </div>
  );
}

function Unavailable() {
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-3 text-center">
      <div className="grid h-16 w-16 place-items-center rounded-full bg-surface-2 text-muted">
        <Clock className="h-7 w-7" />
      </div>
      <h1 className="text-xl font-semibold">This link isn't available</h1>
      <p className="max-w-sm text-sm text-muted">It may have expired or been turned off. Ask the person who shared it for a new link.</p>
    </div>
  );
}

function Player({ token, share }: { token: string; share: PublicShare }) {
  const audio = useRef<HTMLAudioElement>(null);
  const counted = useRef(new Set<string>());
  const [index, setIndex] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [time, setTime] = useState(0);
  const [duration, setDuration] = useState(0);
  const [volume, setVolume] = useState(1);
  const [muted, setMuted] = useState(false);
  const [error, setError] = useState("");
  const [seeking, setSeeking] = useState<number | null>(null);
  const tracks = share.tracks;
  const track = tracks[index];
  const many = tracks.length > 1;
  const src = `${base(token)}/tracks/${track.id}/stream`;

  const go = (i: number, autoplay = true) => {
    if (i < 0 || i >= tracks.length) return;
    setIndex(i);
    setTime(0);
    setError("");
    if (autoplay) setPlaying(true);
  };

  useEffect(() => {
    const a = audio.current;
    if (!a) return;
    if (playing) void a.play().catch(() => setPlaying(false));
    else a.pause();
  }, [playing, src]);

  useEffect(() => {
    if (audio.current) audio.current.volume = muted ? 0 : volume;
  }, [volume, muted]);

  useEffect(() => {
    if (!("mediaSession" in navigator)) return;
    navigator.mediaSession.metadata = new MediaMetadata({
      title: track.title,
      artist: track.artist,
      album: track.album,
      artwork: [{ src: coverUrl(token, track.id) }]
    });
    navigator.mediaSession.setActionHandler("play", () => setPlaying(true));
    navigator.mediaSession.setActionHandler("pause", () => setPlaying(false));
    navigator.mediaSession.setActionHandler("previoustrack", many ? () => go(index - 1) : null);
    navigator.mediaSession.setActionHandler("nexttrack", many ? () => go(index + 1) : null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [track.id, index, many, token]);

  const onPlaying = () => {
    if (counted.current.has(track.id)) return;
    counted.current.add(track.id);
    void api.post(`${base(token)}/tracks/${track.id}/play`).catch(() => undefined);
  };

  const shown = seeking ?? time;
  const total = duration || track.duration_ms / 1000;

  return (
    <div className="flex flex-col items-center">
      <audio
        ref={audio}
        src={src}
        preload="metadata"
        onPlaying={onPlaying}
        onPause={() => setPlaying(false)}
        onPlay={() => setPlaying(true)}
        onTimeUpdate={(e) => setTime(e.currentTarget.currentTime)}
        onLoadedMetadata={(e) => setDuration(Number.isFinite(e.currentTarget.duration) ? e.currentTarget.duration : 0)}
        onEnded={() => (index + 1 < tracks.length ? go(index + 1) : setPlaying(false))}
        onError={() => {
          setPlaying(false);
          setError("This song can't be played right now.");
        }}
      />
      <Cover src={coverUrl(token, track.id)} className="aspect-square w-full max-w-xs rounded-2xl shadow-card sm:max-w-sm" />
      <div className="mt-6 w-full max-w-sm text-center">
        <h1 className="truncate text-2xl font-bold" title={track.title}>
          {track.title}
        </h1>
        <p className="mt-1 truncate text-sm text-muted">{[track.artist, track.album].filter(Boolean).join(" · ") || " "}</p>
      </div>

      <div className="mt-6 w-full max-w-sm">
        <Slider
          value={[Math.min(shown, total || 0)]}
          max={total || 1}
          step={0.5}
          onValueChange={([v]) => setSeeking(v)}
          onValueCommit={([v]) => {
            if (audio.current) audio.current.currentTime = v;
            setTime(v);
            setSeeking(null);
          }}
        />
        <div className="mt-1 flex justify-between text-xs tabular-nums text-muted">
          <span>{formatDuration(shown * 1000)}</span>
          <span>{formatDuration(total * 1000)}</span>
        </div>
      </div>

      <div className="mt-3 flex items-center gap-4">
        {many && (
          <IconButton label="Previous" disabled={index === 0} onClick={() => go(index - 1)}>
            <SkipBack className="h-5 w-5" />
          </IconButton>
        )}
        <button
          type="button"
          aria-label={playing ? "Pause" : "Play"}
          onClick={() => setPlaying((p) => !p)}
          className="grid h-16 w-16 place-items-center rounded-full bg-accent text-[#04140a] shadow-[0_8px_24px_-8px_var(--sd-accent)] transition hover:bg-accent-hover active:scale-95"
        >
          {playing ? <Pause className="h-7 w-7" /> : <Play className="ml-1 h-7 w-7" />}
        </button>
        {many && (
          <IconButton label="Next" disabled={index + 1 >= tracks.length} onClick={() => go(index + 1)}>
            <SkipForward className="h-5 w-5" />
          </IconButton>
        )}
      </div>

      <div className="mt-4 hidden w-40 items-center gap-2 sm:flex">
        <button type="button" aria-label={muted ? "Unmute" : "Mute"} className="text-muted hover:text-foreground" onClick={() => setMuted((m) => !m)}>
          {muted || volume === 0 ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
        </button>
        <Slider value={[muted ? 0 : volume]} max={1} step={0.01} onValueChange={([v]) => (setMuted(false), setVolume(v))} />
      </div>

      {error && <p className="mt-4 text-sm text-warning">{error}</p>}

      <p className="mt-6 text-center text-xs text-muted">
        Shared by {share.shared_by}
        {share.expires_at && <> · Available until {new Date(share.expires_at).toLocaleString()}</>}
      </p>

      {many && (
        <section className="mt-8 w-full">
          <h2 className="mb-2 px-1 text-sm font-semibold">
            {share.title} <span className="font-normal text-muted">· {tracks.length} songs</span>
          </h2>
          <ol className="overflow-hidden rounded-xl border border-border bg-surface-1/70 backdrop-blur">
            {tracks.map((t, i) => (
              <li key={t.id}>
                <button
                  type="button"
                  onClick={() => (i === index ? setPlaying((p) => !p) : go(i))}
                  className={cn("flex w-full items-center gap-3 px-3 py-2 text-left transition hover:bg-surface-2", i === index && "bg-surface-2/70")}
                >
                  <span className={cn("w-6 shrink-0 text-right text-xs tabular-nums text-muted", i === index && "text-accent")}>{i + 1}</span>
                  <Cover src={coverUrl(token, t.id)} className="h-10 w-10 shrink-0 rounded-md" />
                  <span className="min-w-0 flex-1">
                    <span className={cn("block truncate text-sm", i === index && "font-semibold text-accent")}>
                      {t.title}
                      {t.explicit && <span className="ml-1.5 rounded bg-surface-3 px-1 text-[10px] font-semibold text-muted">E</span>}
                    </span>
                    <span className="block truncate text-xs text-muted">{t.artist}</span>
                  </span>
                  <span className="shrink-0 text-xs tabular-nums text-muted">{formatDuration(t.duration_ms)}</span>
                </button>
              </li>
            ))}
          </ol>
        </section>
      )}
    </div>
  );
}

function IconButton({ label, disabled, onClick, children }: { label: string; disabled?: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      aria-label={label}
      disabled={disabled}
      onClick={onClick}
      className="grid h-11 w-11 place-items-center rounded-full text-foreground transition hover:bg-surface-2 disabled:opacity-30"
    >
      {children}
    </button>
  );
}
