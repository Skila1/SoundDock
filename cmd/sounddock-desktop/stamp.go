package main

import "strings"

// serverStamp holds this build's SoundDock address. The server writes its own
// address over the filler when someone downloads the app, so every copy
// talks to the server it came from and has no setting to change it.
//
// Do not edit or format this string: the server looks for it byte for byte.
var serverStamp = "SDDESKTOP-SERVER:################################################################################################################################################################################################################################################################################################################################################################################################################################################################################################################################"

// stampedServer is the address written into this copy, or "" for an
// unstamped development build.
func stampedServer() string {
	v := strings.TrimPrefix(serverStamp, "SDDESKTOP-SERVER:")
	return strings.TrimRight(v, "#")
}
