package httpx

import "runtime"

// fileAcceptGOOS is the running system; a var for its test.
var fileAcceptGOOS = runtime.GOOS

// anyFileAccept is the accept value of a file input that takes any file. On an
// iPhone or iPad an input without one offers the video camera, which this app
// may not open (no microphone text; the shell's StillCamera is the real stop).
// application/octet-stream is every file there. also ("image/*") adds the
// photo camera. Everywhere else it is "": no accept attribute, because
// Android's picker hides files of an unknown type behind one.
func anyFileAccept(also string) string {
	if fileAcceptGOOS != "ios" {
		return ""
	}
	if also == "" {
		return "application/octet-stream"
	}
	return also + ",application/octet-stream"
}
