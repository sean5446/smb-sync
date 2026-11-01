// Package platform isolates the OS-specific behavior the rest of the app needs.
//
// Everything here is build-tagged. Callers get one interface and never branch on
// runtime.GOOS themselves.
package platform

// VolumeID returns a stable identifier for the volume containing path.
//
// Mappings are keyed on this rather than on the path string, because "E:" can
// become "F:" and a USB disk can mount somewhere new on every boot. Binding a
// mapping to whatever now sits at the old path would diff a stranger's disk
// against the baseline and propose mass deletions.
//
// The returned id is opaque: compare it, do not parse it. An empty string with a
// nil error means the platform could not identify the volume cheaply, which
// callers must treat as "unknown", never as "matches".
func VolumeID(path string) (string, error) { return volumeID(path) }
