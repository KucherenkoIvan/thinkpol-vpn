package lab

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func (n *Node) containerName() string { return "thinkpol-lab-" + n.lab.id + "-" + n.Name }

// ProgramsDir is where a test puts the programs of transports: only root can write there.
const ProgramsDir = "/opt/transports"

// tooMuch matches what a relay's container must not get.
var tooMuch = regexp.MustCompile(`--privileged|--(pid|ipc|uts|userns|mount|volumes-from)\b|\bhost\b|unconfined|SYS_|--cap-add[ =]ALL|-v /`)

// runContainer starts a confined node as a real container, with the run
// line docs/runbook-pre-controller.md gives, so that the lab proves that
// very line. What differs: the hub's network namespace, which holds
// nothing but this node's interface, stands in for the Docker network and
// its published port, tmpfs for the volumes, and the lab's image, idle, for
// the operator's, with a tmpfs for what that has in ProgramsDir.
func (n *Node) runContainer(ctx context.Context) error {
	root, err := Root()
	if err != nil {
		return err
	}
	doc, err := os.ReadFile(filepath.Join(root, "docs", "runbook-pre-controller.md"))
	if err != nil {
		return err
	}
	_, line, _ := strings.Cut(string(doc), "```sh\ndocker run -d")
	line, _, _ = strings.Cut(line, "```")
	line = strings.Join(strings.Fields(strings.ReplaceAll(line, "\\\n", " ")), " ")
	if m := tooMuch.FindString(line); m != "" {
		return fmt.Errorf("lab: the runbook's run line gives the container %q: %s", m, line)
	}
	hub := os.Getenv(HubEnv)
	bin := filepath.Join(root, "lab", ".run", hub, "bin")
	for _, r := range [][2]string{
		{"--name thinkpol-relay --restart unless-stopped", "--name " + n.containerName() + " --label " + labelRoot + "=" + root +
			" -e PATH=" + nodePath + " -v " + bin + ":" + BinDir + ":ro -v " + root + ":" + SrcDir + ":ro"},
		{"--network thinkpol-relay", "--network container:" + hub},
		{"-v thinkpol-config:/etc/thinkpol -v thinkpol-data:/var/lib/thinkpol", "--tmpfs /etc/thinkpol --tmpfs /var/lib/thinkpol --tmpfs " + ProgramsDir + ":exec,mode=755"},
		{"-p 443:443/tcp thinkpol thinkpol up", os.Getenv(hubImageEnv) + " sleep infinity"},
	} {
		if !strings.Contains(line, r[0]) {
			return fmt.Errorf("lab: the runbook's run line has no %q: %s", r[0], line)
		}
		line = strings.Replace(line, r[0], r[1], 1)
	}
	_, err = run(ctx, nil, "docker", append([]string{"run", "-d", "--rm"}, strings.Fields(line)...)...)
	return err
}
