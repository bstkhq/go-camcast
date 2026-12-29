// Package server opens webcams once and shares them: the program that holds it reads the
// pictures, and anyone with VLC, a recorder or another RTSP player watches them.
//
// The cameras go on whatever happens to RTSP: a busy port, a stuck viewer or none.
package server
