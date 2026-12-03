package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// openWindow shows a page as its own app window in Microsoft Edge, which
// every Windows 10 and 11 computer has, or in the default browser.
func openWindow(url string) {
	for _, base := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LOCALAPPDATA")} {
		if base == "" {
			continue
		}
		edge := filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe")
		if _, err := os.Stat(edge); err == nil {
			cmd := exec.Command(edge, "--app="+url, "--window-size=460,640")
			if cmd.Start() == nil {
				return
			}
		}
	}
	openURL(url)
}

// openURL opens a page in the default browser.
func openURL(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}
