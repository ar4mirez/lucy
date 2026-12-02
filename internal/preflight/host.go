package preflight

import (
	"context"
	"encoding/json"
	"strings"
)

// host checks the machine's security baseline (LUCY-SEC-007, checklist 4.7): disk encryption, a
// firewall, snapshots of /home, and automatic OS updates. A baseline not met is a warning: lucy
// still runs, but the machine it runs on is weaker. Nothing here needs root; what would is unknown,
// with the command to run.
func host(ctx context.Context, env Env) []Result {
	if env.GOOS == "darwin" {
		return []Result{macEncryption(ctx, env), macFirewall(ctx, env), macSnapshots(ctx, env), macUpdates(ctx, env)}
	}
	return []Result{linuxEncryption(ctx, env), linuxFirewall(ctx, env), linuxSnapshots(ctx, env), linuxUpdates(ctx, env)}
}

func hr(id string) Result { return Result{Area: "host", ID: id} }

// run runs a probe that may not exist; ok is false when the program is missing or failed.
func run(ctx context.Context, env Env, name string, args ...string) (string, bool) {
	if _, err := env.LookPath(name); err != nil {
		return "", false
	}
	out, err := env.Run(ctx, name, args...)
	return out, err == nil
}

// lsblkDev is one device in lsblk's JSON tree.
type lsblkDev struct {
	Name        string     `json:"name"`
	Type        string     `json:"type"`
	Mountpoints []string   `json:"mountpoints"`
	Children    []lsblkDev `json:"children"`
}

// encryptedMounts walks lsblk's tree and returns, for each mount point, whether a crypt device lies
// between it and its disk.
func encryptedMounts(devs []lsblkDev, underCrypt bool, out map[string]bool) {
	for _, d := range devs {
		c := underCrypt || d.Type == "crypt"
		for _, m := range d.Mountpoints {
			if m != "" {
				out[m] = c
			}
		}
		encryptedMounts(d.Children, c, out)
	}
}

func linuxEncryption(ctx context.Context, env Env) Result {
	r := hr("disk-encryption")
	out, ok := run(ctx, env, "lsblk", "--json", "-o", "NAME,TYPE,MOUNTPOINTS")
	var tree struct {
		Blockdevices []lsblkDev `json:"blockdevices"`
	}
	if !ok || json.Unmarshal([]byte(out), &tree) != nil {
		r.Status, r.Detail, r.Fix = Unknown, "lsblk could not list the disks", "check by hand: lsblk -o NAME,TYPE,MOUNTPOINTS (look for a crypt device under / and /home)"
		return r
	}
	mounts := map[string]bool{}
	encryptedMounts(tree.Blockdevices, false, mounts)
	var plain []string
	for _, m := range []string{"/", "/home"} {
		if enc, found := mounts[m]; found && !enc {
			plain = append(plain, m)
		}
	}
	if _, found := mounts["/"]; !found {
		r.Status, r.Detail, r.Fix = Unknown, "lsblk does not show the root filesystem's device", "check by hand: lsblk -o NAME,TYPE,MOUNTPOINTS"
		return r
	}
	if len(plain) > 0 {
		r.Status, r.Detail, r.Fix = Warn, "not on an encrypted device: "+strings.Join(plain, ", "), "encrypt the disk (LUKS) so a lost or stolen machine does not expose lucy's data"
		return r
	}
	r.Status, r.Detail = Pass, "/ and /home are on encrypted (LUKS) devices"
	return r
}

func linuxFirewall(ctx context.Context, env Env) Result {
	r := hr("firewall")
	for _, svc := range []string{"ufw", "firewalld", "nftables"} {
		if out, _ := run(ctx, env, "systemctl", "is-active", svc); strings.TrimSpace(out) == "active" {
			r.Status, r.Detail = Pass, svc+" is active"
			return r
		}
	}
	if _, err := env.LookPath("systemctl"); err != nil {
		r.Status, r.Detail, r.Fix = Unknown, "no systemctl to ask", "check by hand: sudo nft list ruleset"
		return r
	}
	r.Status, r.Detail, r.Fix = Warn, "no firewall service (ufw, firewalld or nftables) is active",
		"enable one, for example: sudo systemctl enable --now nftables (lucy's remote transport binds loopback or the tailnet only)"
	return r
}

func linuxSnapshots(ctx context.Context, env Env) Result {
	r := hr("home-snapshots")
	fs, ok := run(ctx, env, "findmnt", "-n", "-o", "FSTYPE", "--target", "/home")
	fs = strings.TrimSpace(fs)
	if !ok || fs == "" {
		r.Status, r.Detail, r.Fix = Unknown, "findmnt could not name /home's filesystem", "check by hand: findmnt --target /home"
		return r
	}
	if fs != "btrfs" && fs != "zfs" {
		r.Status, r.Detail, r.Fix = Warn, "/home is on "+fs+", which takes no snapshots", "use btrfs or ZFS with scheduled snapshots, or back /home up another way"
		return r
	}
	for _, p := range []string{"/etc/snapper/configs/home", "/etc/timeshift/timeshift.json", "/etc/timeshift.json"} {
		if _, err := env.Lstat(p); err == nil {
			r.Status, r.Detail = Pass, "/home is on "+fs+", with snapshots configured ("+p+")"
			return r
		}
	}
	r.Status, r.Detail, r.Fix = Unknown, "/home is on "+fs+", but no snapper or timeshift configuration was found",
		"check your snapshot schedule by hand (snapper -c home list, or zfs list -t snapshot)"
	return r
}

func linuxUpdates(ctx context.Context, env Env) Result {
	r := hr("os-updates")
	if b, err := env.ReadFile("/etc/apt/apt.conf.d/20auto-upgrades"); err == nil {
		if strings.Contains(string(b), `Unattended-Upgrade "1"`) {
			r.Status, r.Detail = Pass, "unattended-upgrades is on"
		} else {
			r.Status, r.Detail, r.Fix = Warn, "unattended-upgrades is off", "sudo dpkg-reconfigure -plow unattended-upgrades"
		}
		return r
	}
	for _, timer := range []string{"dnf-automatic.timer", "dnf5-automatic.timer", "dnf-automatic-install.timer"} {
		if out, _ := run(ctx, env, "systemctl", "is-enabled", timer); strings.TrimSpace(out) == "enabled" {
			r.Status, r.Detail = Pass, timer+" is enabled"
			return r
		}
	}
	if _, err := env.LookPath("pacman"); err == nil {
		r.Status, r.Detail, r.Fix = Warn, "this system updates only by hand (pacman)", "update regularly: sudo pacman -Syu"
		return r
	}
	r.Status, r.Detail, r.Fix = Unknown, "no automatic update service lucy knows was found", "check your distribution's automatic updates by hand"
	return r
}

func macEncryption(ctx context.Context, env Env) Result {
	r := hr("disk-encryption")
	out, ok := run(ctx, env, "fdesetup", "status")
	switch {
	case !ok:
		r.Status, r.Detail, r.Fix = Unknown, "fdesetup status did not answer", "check by hand: fdesetup status"
	case strings.Contains(out, "FileVault is On"):
		r.Status, r.Detail = Pass, "FileVault is on"
	default:
		r.Status, r.Detail, r.Fix = Warn, "FileVault is off", "turn FileVault on in System Settings, Privacy & Security"
	}
	return r
}

func macFirewall(ctx context.Context, env Env) Result {
	r := hr("firewall")
	out, ok := run(ctx, env, "/usr/libexec/ApplicationFirewall/socketfilterfw", "--getglobalstate")
	switch {
	case !ok:
		r.Status, r.Detail, r.Fix = Unknown, "the application firewall did not answer", "check by hand: /usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate"
	case strings.Contains(strings.ToLower(out), "enabled"):
		r.Status, r.Detail = Pass, "the application firewall is on"
	default:
		r.Status, r.Detail, r.Fix = Warn, "the application firewall is off", "turn it on in System Settings, Network, Firewall"
	}
	return r
}

func macSnapshots(ctx context.Context, env Env) Result {
	r := hr("home-snapshots")
	out, ok := run(ctx, env, "tmutil", "destinationinfo")
	switch {
	case !ok:
		r.Status, r.Detail, r.Fix = Unknown, "tmutil did not answer (it may need Full Disk Access)", "check by hand: tmutil destinationinfo"
	case strings.Contains(out, "No destinations configured"):
		r.Status, r.Detail, r.Fix = Warn, "Time Machine has no destination", "set up Time Machine in System Settings, General"
	default:
		r.Status, r.Detail = Pass, "Time Machine has a destination"
	}
	return r
}

func macUpdates(ctx context.Context, env Env) Result {
	r := hr("os-updates")
	out, ok := run(ctx, env, "softwareupdate", "--schedule")
	switch {
	case !ok:
		r.Status, r.Detail, r.Fix = Unknown, "softwareupdate did not answer", "check by hand: softwareupdate --schedule"
	case strings.Contains(strings.ToLower(out), "is on") || strings.Contains(strings.ToLower(out), "turned on"):
		r.Status, r.Detail = Pass, "automatic update checks are on"
	default:
		r.Status, r.Detail, r.Fix = Warn, "automatic update checks are off", "turn them on in System Settings, General, Software Update"
	}
	return r
}
