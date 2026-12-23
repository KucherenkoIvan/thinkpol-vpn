package lab

import (
	"encoding/json"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
)

// Paths inside every node.
const (
	// BinDir holds the lab's binary directory (lab/doc.go), read-only: the
	// cross-compiled thinkpol binary, the lab's tools and the test binaries
	// built by GoTest.
	BinDir = "/opt/thinkpol/bin"
	// SrcDir holds the checkout, read-only, so tests run by GoTest find their
	// testdata.
	SrcDir = "/src"
)

// DeadEndNameserver is the nameserver every node gives Docker's embedded
// resolver (127.0.0.11): an address nothing answers. Docker forwards a name
// it doesn't know to the nameservers it read from the host's resolv.conf,
// and asks them from the host's network namespace, where the sealing can't
// reach (Docker 29 every one of them, Docker 27 only loopback ones such as
// systemd-resolved's). A container's own nameservers it asks from the
// container's namespace, through the node's routes, which the sealing leaves
// no way out. It is in 198.18.0.0/15, reserved for benchmarking (RFC 2544),
// not in the documentation ranges lab tests assign inside nodes: no lab
// network or test may reach it (subnetPool refuses a pool that contains it,
// TestOnlyTheNodesUseTheDeadEndNameserver checks the code).
const DeadEndNameserver = "198.18.0.53"

// seccompProfilePath, relative to the checkout, is Docker's default seccomp
// profile plus one rule: pivot_root with CAP_SYS_ADMIN, which the default
// never allows and every worker sandbox needs. make lab-seccomp generates it
// (lab/seccompgen) from the pinned moby/profiles/seccomp. Docker Desktop
// runs containers without seccomp, so only a Linux host shows the denial.
// Compose reads the file on the host.
var seccompProfilePath = filepath.Join("lab", "seccomp.json")

// Labels on every container and network of a lab. The harness tears down
// only projects whose every container and network carries LabelLab.
const (
	LabelLab  = "org.thinkpol.lab"      // "1"
	LabelRoot = "org.thinkpol.lab.root" // the checkout that started the lab
)

// The Compose file is generated as JSON, which Compose reads as YAML.
type composeFile struct {
	Name     string                    `json:"name"`
	Networks map[string]composeNetwork `json:"networks"`
	Services map[string]composeService `json:"services"`
}

type composeNetwork struct {
	EnableIPv6 bool              `json:"enable_ipv6"`
	Labels     map[string]string `json:"labels"`
	DriverOpts map[string]string `json:"driver_opts"`
	IPAM       composeIPAM       `json:"ipam"`
}

type composeIPAM struct {
	Config []composeSubnet `json:"config"`
}

type composeSubnet struct {
	Subnet  string `json:"subnet"`
	Gateway string `json:"gateway"`
}

// subnetConfig fixes the Docker bridge's address at the subnet's first one;
// Docker would pick the same but not report it.
func subnetConfig(p netip.Prefix) composeSubnet {
	return composeSubnet{Subnet: p.String(), Gateway: p.Addr().Next().String()}
}

type composeService struct {
	Image       string              `json:"image"`
	Platform    string              `json:"platform"`
	Hostname    string              `json:"hostname"`
	Init        bool                `json:"init"`
	Command     []string            `json:"command"`
	StopSignal  string              `json:"stop_signal,omitempty"`
	Tmpfs       []string            `json:"tmpfs,omitempty"`
	Cgroup      string              `json:"cgroup,omitempty"`
	Privileged  bool                `json:"privileged,omitempty"`
	ReadOnly    bool                `json:"read_only,omitempty"`
	CapDrop     []string            `json:"cap_drop,omitempty"`
	CapAdd      []string            `json:"cap_add"`
	MemLimit    string              `json:"mem_limit,omitempty"`
	PidsLimit   int                 `json:"pids_limit,omitempty"`
	SecurityOpt []string            `json:"security_opt"`
	DNS         []string            `json:"dns"`
	Devices     []string            `json:"devices"`
	Sysctls     map[string]string   `json:"sysctls,omitempty"`
	Environment map[string]string   `json:"environment"`
	Labels      map[string]string   `json:"labels"`
	Volumes     []string            `json:"volumes"`
	Networks    map[string]struct{} `json:"networks"`
}

// image is what renderCompose runs every node from.
type image struct {
	ref      string
	platform string // linux/<arch>[/<variant>]
}

// renderCompose turns a topology into a Compose file. root is the checkout,
// mounted read-only together with binDir, the binaries the lab runs. No
// container names: Compose names containers after the project. Subnets are
// the ones allocated for this lab.
func renderCompose(project string, topo Topology, img image, root, binDir string, subnets map[string]netSubnets) ([]byte, error) {
	if err := topo.Validate(); err != nil {
		return nil, err
	}
	labels := map[string]string{LabelLab: "1", LabelRoot: root}
	f := composeFile{
		Name:     project,
		Networks: map[string]composeNetwork{},
		Services: map[string]composeService{},
	}
	for _, n := range topo.Networks {
		s := subnets[n.Name]
		ipam := composeIPAM{Config: []composeSubnet{subnetConfig(s.v4)}}
		if s.v6.IsValid() {
			ipam.Config = append(ipam.Config, subnetConfig(s.v6))
		}
		f.Networks[n.Name] = composeNetwork{
			EnableIPv6: !n.IPv4Only,
			Labels:     labels,
			// Docker would NAT whatever reaches the bridge out to the real
			// network; nodes have no route there anyway (see configureNode).
			// In its default "nat" gateway mode Docker 28 and later also
			// drop, in the host's raw PREROUTING, a packet to a container's
			// address that didn't arrive on that container's own bridge.
			// Where the host has br_netfilter, that sees frames a node sends
			// to the router for a node on another lab network: every packet
			// the router would forward. "routed" has no such rule, and no
			// NAT; Docker 27.0+ accepts it, while "nat-unprotected", the
			// other mode without the rule, needs 28.
			// enable_ip_masquerade=false is redundant with "routed" and kept
			// on purpose: a second guard if the gateway mode is ever
			// ignored or changed.
			DriverOpts: map[string]string{
				"com.docker.network.bridge.enable_ip_masquerade": "false",
				"com.docker.network.bridge.gateway_mode_ipv4":    "routed",
				"com.docker.network.bridge.gateway_mode_ipv6":    "routed",
			},
			IPAM: ipam,
		}
	}
	for _, n := range topo.Nodes {
		cmd := n.Command
		if len(cmd) == 0 {
			cmd = []string{"sleep", "infinity"}
		}
		// Nothing of the node's own runs before the harness has sealed it.
		cmd = append([]string{"sh", "-c", `while [ ! -e ` + sealedMarker + ` ]; do sleep 0.1; done; exec "$@"`, sealWait}, cmd...)
		if n.Systemd {
			cmd = systemdCommand
		}
		svc := composeService{
			Image:      img.ref,
			Platform:   img.platform,
			Hostname:   n.Name,
			Init:       !n.Systemd,
			Command:    cmd,
			Privileged: n.Privileged,
			// NET_ADMIN for links, routes and nftables, NET_RAW for ping and
			// tcpdump, SYS_ADMIN for network namespaces (mounts under
			// /run/netns) and the writable /proc/sys/net (see configureNode).
			CapAdd: []string{"NET_ADMIN", "NET_RAW", "SYS_ADMIN"},
			// Docker's AppArmor profile, where the host has AppArmor, denies
			// the mounts that network namespaces need, even with SYS_ADMIN.
			// Its default seccomp profile denies pivot_root (seccompProfilePath).
			SecurityOpt: []string{"apparmor=unconfined", "seccomp=" + filepath.Join(root, seccompProfilePath)},
			DNS:         []string{DeadEndNameserver},
			Devices:     []string{"/dev/net/tun"},
			Environment: nodeEnv(n),
			Labels:      labels,
			Volumes: []string{
				binDir + ":" + BinDir + ":ro",
				root + ":" + SrcDir + ":ro",
			},
			Networks: map[string]struct{}{},
		}
		if n.Systemd {
			// systemd halts on SIGRTMIN+3; /run is a tmpfs, as a host's is;
			// its own cgroup namespace, which the command makes writable.
			svc.StopSignal, svc.Tmpfs, svc.Cgroup = "SIGRTMIN+3", []string{"/run", "/run/lock"}, "private"
		}
		if n.Name == "gotest" {
			// In memory: tests that sync files wait minutes on a busy disk.
			// Not /tmp, which the pool's reset has to see.
			svc.Tmpfs = []string{"/gotest-tmp:exec,mode=755,size=1g"}
			svc.Environment["TMPDIR"] = "/gotest-tmp"
		}
		if n.Confined {
			confine(&svc)
		}
		if n.Forward {
			svc.Sysctls = map[string]string{
				"net.ipv4.ip_forward":          "1",
				"net.ipv6.conf.all.forwarding": "1",
			}
		}
		for _, net := range n.Networks {
			svc.Networks[net] = struct{}{}
		}
		f.Services[n.Name] = svc
	}
	return json.MarshalIndent(f, "", "  ")
}

func nodeEnv(n NodeSpec) map[string]string {
	env := map[string]string{
		"PATH":         BinDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"THINKPOL_LAB": "1",
		"LAB_NODE":     n.Name,
	}
	maps.Copy(env, n.Env)
	return env
}

// confine gives a confined node's service the run line (NodeSpec.Confined)
// and nothing of the lab's own: Docker's default AppArmor and seccomp
// profiles (no security_opt but no-new-privileges), no capability but
// ConfinedCaps, the run line's sysctls and limits.
func confine(svc *composeService) {
	svc.CapDrop, svc.CapAdd = []string{"ALL"}, slices.Clone(ConfinedCaps)
	svc.SecurityOpt = []string{"no-new-privileges:true"}
	svc.ReadOnly, svc.Tmpfs = true, slices.Clone(ConfinedTmpfs)
	svc.Sysctls = maps.Clone(ConfinedSysctls)
	svc.MemLimit, svc.PidsLimit = ConfinedMemory, ConfinedPids
}

// sealWait is the $0 of a node's command while it waits for the seal,
// which a snapshot waits to see gone (Node.waitCommand).
const sealWait = "wait-for-seal"

// sealScript, in a systemd node, is its sealing script (configureNode),
// kept for the node's next start: /run, where the marker is, is a tmpfs.
const sealScript = "/etc/lab/seal.sh"

// systemdCommand is a systemd node's main process: sealed again first
// when the node restarts (Node.Restart), else waiting for the harness to seal it,
// then its cgroups made writable (Docker mounts them read-only in an
// unprivileged container) and systemd exec'd as PID 1. In a container
// systemd reads its arguments as the kernel's command line.
var systemdCommand = []string{"sh", "-c",
	`if [ -x ` + sealScript + ` ]; then ` + sealScript + ` || exit 1; fi; ` +
		`while [ ! -e ` + sealedMarker + ` ]; do sleep 0.1; done; ` +
		`mount -o remount,rw /sys/fs/cgroup || exit 1; exec "$@"`,
	sealWait, "/lib/systemd/systemd",
	"systemd.mask=systemd-resolved.service", "systemd.mask=systemd-networkd.service", "systemd.mask=nginx.service",
}
