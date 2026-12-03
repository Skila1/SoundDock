package main

import "os/exec"

func openWindow(url string) { openURL(url) }

func openURL(url string) { _ = exec.Command("open", url).Start() }
