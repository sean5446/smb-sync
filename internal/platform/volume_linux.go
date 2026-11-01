//go:build linux

package platform

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// volumeID resolves the filesystem UUID by finding the mount point that owns
// the path, then reverse-mapping its device through /dev/disk/by-uuid.
//
// A filesystem UUID survives remounts and drive-letter-equivalent churn, which
// a device node like /dev/sdb1 does not.
func volumeID(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	device, err := deviceForPath(abs)
	if err != nil || device == "" {
		return "", err
	}
	if uuid := uuidForDevice(device); uuid != "" {
		return "uuid:" + uuid, nil
	}
	// Better than nothing, and still stable for the common case of a fixed
	// internal disk. Marked distinctly so it is never confused with a UUID.
	return "dev:" + device, nil
}

// deviceForPath returns the device backing the longest mount point that is a
// prefix of abs.
func deviceForPath(abs string) (string, error) {
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return "", err
	}
	defer f.Close()

	bestLen := -1
	best := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		dev, mount := fields[0], unescapeMount(fields[1])
		if !underMount(abs, mount) {
			continue
		}
		if len(mount) > bestLen {
			bestLen, best = len(mount), dev
		}
	}
	return best, sc.Err()
}

func underMount(abs, mount string) bool {
	if mount == "/" {
		return true
	}
	return abs == mount || strings.HasPrefix(abs, strings.TrimSuffix(mount, "/")+"/")
}

// unescapeMount decodes the octal escapes /proc/mounts uses for spaces and tabs.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

func uuidForDevice(device string) string {
	const byUUID = "/dev/disk/by-uuid"
	entries, err := os.ReadDir(byUUID)
	if err != nil {
		return ""
	}
	target, err := filepath.EvalSymlinks(device)
	if err != nil {
		target = device
	}
	for _, e := range entries {
		link := filepath.Join(byUUID, e.Name())
		resolved, err := filepath.EvalSymlinks(link)
		if err != nil {
			continue
		}
		if resolved == target {
			return e.Name()
		}
	}
	return ""
}
