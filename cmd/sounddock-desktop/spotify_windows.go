package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
)

// On Windows, Spotify reports what it plays to the system media controls
// (the panel that appears with the volume keys). A hidden Windows PowerShell
// reads that once a second, so no Spotify account or developer app is needed.

const readScript = `
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
  $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1'
} | Select-Object -First 1
function Await($op, [Type]$type) {
  $task = $asTask.MakeGenericMethod($type).Invoke($null, @($op))
  [void]$task.Wait(5000)
  $task.Result
}
$null = [Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager, Windows.Media.Control, ContentType = WindowsRuntime]
$mgr = Await ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager]::RequestAsync()) ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager])
while ($true) {
  $out = @{ running = $false }
  try {
    $s = $mgr.GetSessions() | Where-Object { $_.SourceAppUserModelId -like '*Spotify*' } | Select-Object -First 1
    if ($s) {
      $p = Await ($s.TryGetMediaPropertiesAsync()) ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionMediaProperties])
      $tl = $s.GetTimelineProperties()
      $pb = $s.GetPlaybackInfo()
      $playing = $pb.PlaybackStatus.ToString() -eq 'Playing'
      $pos = $tl.Position.TotalMilliseconds
      if ($playing -and $tl.LastUpdatedTime.Year -gt 2000) {
        $pos += ([DateTimeOffset]::Now - $tl.LastUpdatedTime).TotalMilliseconds
      }
      $out = @{ running = $true; playing = $playing; title = $p.Title; artist = $p.Artist; album = $p.AlbumTitle;
        position_ms = [int64]$pos; duration_ms = [int64]$tl.EndTime.TotalMilliseconds }
    }
  } catch { $out = @{ running = $false; error = $_.Exception.Message } }
  [Console]::Out.WriteLine(($out | ConvertTo-Json -Compress))
  [Console]::Out.Flush()
  Start-Sleep -Milliseconds 1000
}
`

// muteScript turns Spotify's own audio down to silence on every output
// device, leaving everything else on the computer alone. It uses each
// session's channel volumes (Windows refuses the simpler mute switch on some
// builds). Muting prints the levels it replaced as "pid=l1,l2;..." so they can
// be put back exactly; {{RESTORE}} carries them back when unmuting.
const muteScript = `
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Globalization;
using System.Runtime.InteropServices;
namespace SDMute {
  [ComImport, Guid("BCDE0395-E52F-467C-8E3D-C4579291692E")] class MMDeviceEnumerator {}
  [ComImport, Guid("A95664D2-9614-4F35-A746-DE8DB63617E6"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IMMDeviceEnumerator { [PreserveSig] int EnumAudioEndpoints(int flow, int mask, out IMMDeviceCollection devices); }
  [ComImport, Guid("0BD7A1BE-7A1A-44DB-8397-CC5392387B5E"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IMMDeviceCollection { [PreserveSig] int GetCount(out int n); [PreserveSig] int Item(int i, out IMMDevice d); }
  [ComImport, Guid("D666063F-1587-4E43-81F1-B948E807363F"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IMMDevice { [PreserveSig] int Activate(ref Guid iid, int ctx, IntPtr p, [MarshalAs(UnmanagedType.IUnknown)] out object o); }
  [ComImport, Guid("77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IAudioSessionManager2 { int A(); int B(); [PreserveSig] int GetSessionEnumerator(out IAudioSessionEnumerator e); }
  [ComImport, Guid("E2F5BB11-0570-40CA-ACDD-3AA01277DEE8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IAudioSessionEnumerator { [PreserveSig] int GetCount(out int n); [PreserveSig] int GetSession(int i, out IAudioSessionControl2 s); }
  [ComImport, Guid("bfb7ff88-7239-4fc9-8fa2-07c950be9c6d"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IAudioSessionControl2 {
    int A(); int B(); int C(); int D(); int E(); int F(); int G(); int H(); int I();
    int J(); int K(); [PreserveSig] int GetProcessId(out uint pid);
  }
  [ComImport, Guid("1C158861-B533-4B30-B1CF-E853E51C59B8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
  interface IChannelAudioVolume {
    [PreserveSig] int GetChannelCount(out uint n);
    [PreserveSig] int SetChannelVolume(uint i, float level, ref Guid ctx);
    [PreserveSig] int GetChannelVolume(uint i, out float level);
  }
  public static class Audio {
    static List<KeyValuePair<uint, IChannelAudioVolume>> Spotify() {
      var found = new List<KeyValuePair<uint, IChannelAudioVolume>>();
      var en = (IMMDeviceEnumerator)(new MMDeviceEnumerator());
      IMMDeviceCollection devs;
      if (en.EnumAudioEndpoints(0, 1, out devs) != 0) return found;
      int n; devs.GetCount(out n);
      Guid iid = typeof(IAudioSessionManager2).GUID;
      for (int d = 0; d < n; d++) {
        IMMDevice dev; if (devs.Item(d, out dev) != 0) continue;
        object o; if (dev.Activate(ref iid, 23, IntPtr.Zero, out o) != 0) continue;
        IAudioSessionEnumerator se; if (((IAudioSessionManager2)o).GetSessionEnumerator(out se) != 0) continue;
        int c; se.GetCount(out c);
        for (int i = 0; i < c; i++) {
          IAudioSessionControl2 s; if (se.GetSession(i, out s) != 0) continue;
          uint pid; if (s.GetProcessId(out pid) != 0 || pid == 0) continue;
          string name;
          try { name = Process.GetProcessById((int)pid).ProcessName; } catch { continue; }
          if (!name.Equals("Spotify", StringComparison.OrdinalIgnoreCase)) continue;
          var vol = s as IChannelAudioVolume;
          if (vol != null) found.Add(new KeyValuePair<uint, IChannelAudioVolume>(pid, vol));
        }
      }
      return found;
    }
    public static string Mute() {
      var saved = new List<string>();
      Guid g = Guid.Empty;
      foreach (var kv in Spotify()) {
        uint ch; if (kv.Value.GetChannelCount(out ch) != 0) continue;
        var levels = new List<string>();
        bool silent = true;
        for (uint i = 0; i < ch; i++) {
          float l; kv.Value.GetChannelVolume(i, out l);
          if (l > 0.0001f) silent = false;
          levels.Add(l.ToString("0.####", CultureInfo.InvariantCulture));
        }
        if (!silent) saved.Add(kv.Key + "=" + String.Join(",", levels.ToArray()));
        for (uint i = 0; i < ch; i++) kv.Value.SetChannelVolume(i, 0f, ref g);
      }
      return String.Join(";", saved.ToArray());
    }
    public static int Unmute(string restore) {
      var prev = new Dictionary<uint, string[]>();
      foreach (var part in (restore ?? "").Split(';')) {
        var kv = part.Split('=');
        uint pid;
        if (kv.Length == 2 && UInt32.TryParse(kv[0], out pid)) prev[pid] = kv[1].Split(',');
      }
      int changed = 0;
      Guid g = Guid.Empty;
      foreach (var kv in Spotify()) {
        uint ch; if (kv.Value.GetChannelCount(out ch) != 0) continue;
        string[] levels; prev.TryGetValue(kv.Key, out levels);
        for (uint i = 0; i < ch; i++) {
          float l = 1f;
          if (levels != null && i < levels.Length) float.TryParse(levels[i], NumberStyles.Float, CultureInfo.InvariantCulture, out l);
          kv.Value.SetChannelVolume(i, l, ref g);
        }
        changed++;
      }
      return changed;
    }
  }
}
'@
{{CALL}}
`

func hiddenPowerShell(script string) *exec.Cmd {
	// -EncodedCommand: scripts piped to -Command - run line by line, which
	// breaks multi-line blocks.
	enc := utf16.Encode([]rune(script))
	raw := make([]byte, len(enc)*2)
	for i, c := range enc {
		raw[i*2], raw[i*2+1] = byte(c), byte(c>>8)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
	return cmd
}

type windowsReader struct {
	mu   sync.Mutex
	last spotifyState
	seen time.Time
	cmd  *exec.Cmd
	stop chan struct{}
	// restore holds Spotify's volume levels from before it was muted.
	restore string
}

func newSpotifyReader() spotifyReader {
	r := &windowsReader{stop: make(chan struct{})}
	go r.run()
	return r
}

// run keeps the PowerShell reader alive and records each line it prints.
func (r *windowsReader) run() {
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		cmd := hiddenPowerShell(readScript)
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			r.set(spotifyState{Err: "could not start the Spotify reader: " + err.Error()})
			time.Sleep(5 * time.Second)
			continue
		}
		r.mu.Lock()
		r.cmd = cmd
		r.mu.Unlock()
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			var raw struct {
				Running    bool   `json:"running"`
				Playing    bool   `json:"playing"`
				Title      string `json:"title"`
				Artist     string `json:"artist"`
				Album      string `json:"album"`
				PositionMS int64  `json:"position_ms"`
				DurationMS int64  `json:"duration_ms"`
				Error      string `json:"error"`
			}
			if json.Unmarshal(sc.Bytes(), &raw) != nil {
				continue
			}
			st := spotifyState{
				Running: raw.Running, Playing: raw.Playing, Title: strings.TrimSpace(raw.Title),
				Artists: splitArtists(raw.Artist), Album: strings.TrimSpace(raw.Album),
				PositionMS: int(raw.PositionMS), DurationMS: int(raw.DurationMS), Err: raw.Error,
			}
			if st.Title != "" {
				st.TrackKey = strings.ToLower(st.Title + "|" + raw.Artist + "|" + st.Album)
			}
			clampPosition(&st)
			r.set(st)
		}
		_ = cmd.Wait()
		select {
		case <-r.stop:
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (r *windowsReader) set(st spotifyState) {
	r.mu.Lock()
	r.last, r.seen = st, time.Now()
	r.mu.Unlock()
}

func (r *windowsReader) Read() spotifyState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.seen) > 10*time.Second {
		return spotifyState{Err: "waiting for Windows to report what is playing"}
	}
	return r.last
}

func (r *windowsReader) SetMuted(muted bool) error {
	r.mu.Lock()
	restore := r.restore
	r.mu.Unlock()
	call := "[SDMute.Audio]::Mute()"
	if !muted {
		// Levels are digits, dots, commas, = and ; only, so they are safe inside quotes.
		call = "[SDMute.Audio]::Unmute('" + restore + "')"
	}
	out, err := hiddenPowerShell(strings.ReplaceAll(muteScript, "{{CALL}}", call)).Output()
	if err != nil {
		return fmt.Errorf("could not change Spotify's volume: %v", err)
	}
	r.mu.Lock()
	if muted {
		// Keep earlier levels if Spotify was already silent (muted twice).
		if saved := strings.TrimSpace(string(out)); saved != "" && validLevels(saved) {
			r.restore = saved
		}
	} else {
		r.restore = ""
	}
	r.mu.Unlock()
	return nil
}

func validLevels(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9') && !strings.ContainsRune(".,=;", c) {
			return false
		}
	}
	return true
}

func (r *windowsReader) Close() {
	close(r.stop)
	r.mu.Lock()
	if r.cmd != nil && r.cmd.Process != nil {
		_ = r.cmd.Process.Kill()
	}
	r.mu.Unlock()
}
