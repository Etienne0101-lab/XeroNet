// Package cli implements the `ngpfi` command surface (master prompt §6.1).
// Every command supports --json. Exit codes: 0 success, 1 generic error,
// 2 validation error, 3 precondition unmet, 4 degraded-but-running.
// Commands that depend on a later phase say so plainly and exit 3 instead
// of pretending to work.
package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"ngpfi/cli/internal/apply"
	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/doctor"
	"ngpfi/cli/internal/failover"
	"ngpfi/cli/internal/render"
	"ngpfi/cli/internal/version"
	"ngpfi/config/examples"
)

var singleNodeExample = examples.SingleNode

const (
	ExitOK         = 0
	ExitGeneric    = 1
	ExitValidation = 2
	ExitPrecond    = 3
	ExitDegraded   = 4
)

type options struct {
	JSON      bool
	Config    string
	StateDir  string
	OutDir    string
	Dir       string
	Root      string
	Plan      bool
	DryRun    bool
	Sticky    bool
	Layer     string
	Follow    bool
	Target    string // render target: openwrt | opnsense
	Daemon    bool
	ActivateD bool // --activate-deadmesh (internal, used by the deadmesh unit)
}

// Execute runs the CLI; args excludes the program name.
func Execute(args []string) int {
	opts, pos, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ngpfi: %v\n", err)
		return ExitGeneric
	}
	if len(pos) == 0 {
		printUsage(os.Stdout)
		return ExitOK
	}
	cmd, rest := pos[0], pos[1:]
	switch cmd {
	case "help", "--help", "-h":
		printUsage(os.Stdout)
		return ExitOK
	case "version":
		return cmdVersion(opts)
	case "init":
		return cmdInit(opts)
	case "validate":
		return cmdValidate(opts, rest)
	case "render":
		return cmdRender(opts, rest)
	case "apply":
		return cmdApply(opts, rest)
	case "role":
		return cmdRole(opts, rest)
	case "health":
		return cmdHealth(opts)
	case "uplink":
		return cmdUplink(opts, rest)
	case "mesh":
		return cmdMesh(opts, rest)
	case "dtn":
		return cmdDTN(opts, rest)
	case "services":
		return cmdServices(opts, rest)
	case "logs":
		return cmdLogs(opts)
	case "doctor":
		return cmdDoctor(opts)
	default:
		fmt.Fprintf(os.Stderr, "ngpfi: unknown command %q\n", cmd)
		printUsage(os.Stderr)
		return ExitGeneric
	}
}

func parseArgs(args []string) (options, []string, error) {
	var opts options
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		takeValue := func(name string) (string, error) {
			if strings.Contains(a, "=") {
				return strings.SplitN(a, "=", 2)[1], nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", name)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--json":
			opts.JSON = true
		case a == "--sticky":
			opts.Sticky = true
		case a == "--plan":
			opts.Plan = true
		case a == "--dry-run":
			opts.DryRun = true
		case a == "--root" || strings.HasPrefix(a, "--root="):
			v, err := takeValue("--root")
			if err != nil {
				return opts, nil, err
			}
			opts.Root = v
		case a == "-f" || a == "--follow":
			opts.Follow = true
		case a == "--daemon":
			opts.Daemon = true
		case a == "--activate-deadmesh":
			opts.ActivateD = true
		case a == "--config" || strings.HasPrefix(a, "--config="):
			v, err := takeValue("--config")
			if err != nil {
				return opts, nil, err
			}
			opts.Config = v
		case a == "--state-dir" || strings.HasPrefix(a, "--state-dir="):
			v, err := takeValue("--state-dir")
			if err != nil {
				return opts, nil, err
			}
			opts.StateDir = v
		case a == "--out" || strings.HasPrefix(a, "--out="):
			v, err := takeValue("--out")
			if err != nil {
				return opts, nil, err
			}
			opts.OutDir = v
		case a == "--dir" || strings.HasPrefix(a, "--dir="):
			v, err := takeValue("--dir")
			if err != nil {
				return opts, nil, err
			}
			opts.Dir = v
		case a == "--layer" || strings.HasPrefix(a, "--layer="):
			v, err := takeValue("--layer")
			if err != nil {
				return opts, nil, err
			}
			opts.Layer = v
		case a == "--target" || strings.HasPrefix(a, "--target="):
			v, err := takeValue("--target")
			if err != nil {
				return opts, nil, err
			}
			opts.Target = v
		case strings.HasPrefix(a, "-"):
			return opts, nil, fmt.Errorf("unknown flag %q", a)
		default:
			pos = append(pos, a)
		}
	}
	return opts, pos, nil
}

func printUsage(w *os.File) {
	fmt.Fprint(w, `ngpfi — Next-Generation Platform for Free/Independent Connectivity

Usage: ngpfi [--json] [--config <file>] [--state-dir <dir>] <command> [args]

Commands:
  init                      scaffold config dir + validate schema
  validate <config>         schema + semantic validation
  render <config>           emit per-node artifacts to ./out/<node-id>/ (or --out)
                            [--target openwrt|opnsense]
  apply <config>            apply rendered artifacts to their real destinations
                            [--root <dir>] [--plan] [--dry-run]
                            [--dir <staging-dir>] (Phase 0 staging layout)
                            [--target openwrt|opnsense]
  role set <node-id> <role> change a node's role in the config
  health                    aggregate node + uplink health
  uplink status             per-tier state, active path, latency
  uplink failover <tier>    force path (expires after 1h unless --sticky)
  mesh peers                BATMAN-adv + Reticulum peer table
  dtn queue                 depth, oldest bundle, next sync ETA
  dtn flush                 force sync attempt
  services list|start|stop  service plane control
  logs [-f] [--layer L]     structured logs
  doctor                    preflight: hardware, radios, power, perms
  version                   print version

Exit codes: 0 success · 1 generic error · 2 validation error ·
            3 precondition unmet · 4 degraded-but-running
`)
}

// ---- output helpers ----

func emit(opts options, code int, status string, data interface{}, msg string) int {
	if opts.JSON {
		out := map[string]interface{}{"status": status}
		if data != nil {
			out["data"] = data
		}
		if msg != "" {
			out["message"] = msg
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
	} else if msg != "" {
		fmt.Println(msg)
	}
	return code
}

func failJSON(opts options, code int, msg string) int {
	if opts.JSON {
		out := map[string]interface{}{"status": "error", "message": msg}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Fprintln(os.Stderr, string(b))
	} else {
		fmt.Fprintln(os.Stderr, "ngpfi: "+msg)
	}
	return code
}

func stateDir(opts options) string {
	if opts.StateDir != "" {
		return opts.StateDir
	}
	if env := os.Getenv("NGPFI_STATE_DIR"); env != "" {
		return env
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "ngpfi")
}

func defaultConfigPath(opts options) string {
	if opts.Config != "" {
		return opts.Config
	}
	for _, p := range []string{"ngpfi.yaml", filepath.Join("ngpfi-config", "ngpfi.yaml")} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// ---- commands ----

func cmdVersion(opts options) int {
	if opts.JSON {
		fmt.Printf("{\n  \"status\": \"ok\",\n  \"data\": {\"version\": %q, \"go\": %q, \"os\": %q, \"arch\": %q}\n}\n",
			version.Version, runtimeVersion(), goOS(), goArch())
		return ExitOK
	}
	fmt.Printf("ngpfi %s (%s/%s)\n", version.Version, goOS(), goArch())
	return ExitOK
}

func cmdInit(opts options) int {
	dir := opts.Dir
	if dir == "" {
		dir = "ngpfi-config"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return failJSON(opts, ExitGeneric, fmt.Sprintf("cannot create %s: %v", dir, err))
	}
	path := filepath.Join(dir, "ngpfi.yaml")
	if err := writeIfChanged(path, string(singleNodeExample)); err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	if _, _, err := config.Load(path); err != nil {
		return failJSON(opts, ExitValidation, err.Error())
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"config": path},
		fmt.Sprintf("initialized %s (single-node example, valid). Edit it, then run: ngpfi validate %s", path, path))
}

func cmdValidate(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "validate requires a config path")
	}
	cfg, _, err := config.Load(rest[0])
	if err != nil {
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors},
				"INVALID: "+rest[0]+"\n  - "+strings.Join(ve.Errors, "\n  - "))
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"nodes": len(cfg.Nodes), "path": rest[0]},
		fmt.Sprintf("OK: %s is valid (%d node(s))", rest[0], len(cfg.Nodes)))
}

func cmdRender(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "render requires a config path")
	}
	cfg, _, err := config.Load(rest[0])
	if err != nil {
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	target, err := render.ParseTarget(opts.Target)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	out := opts.OutDir
	if out == "" {
		out = "./out"
	}
	written, err := render.RenderWithTarget(cfg, out, target)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"out": out, "target": string(target), "files": written},
		fmt.Sprintf("rendered %d file(s) to %s (target %s)", len(written), out, target))
}

// cmdApply writes rendered artifacts to their real destinations (ADR-007).
// --root <dir> selects the filesystem root ("/" = the live system;
// a sandbox dir for testing). --dir keeps the Phase 0 staging layout
// (<dir>/<node-id>/<artifact>) and is mutually exclusive with --root.
// --plan / --dry-run print the plan (with diffs) and write nothing.
// Without --root/--dir, the root is "/" and root privileges are required.
func cmdApply(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "apply requires a config path")
	}
	cfg, _, err := config.Load(rest[0])
	if err != nil {
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	target, err := render.ParseTarget(opts.Target)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	if opts.Dir != "" && opts.Root != "" {
		return failJSON(opts, ExitGeneric, "--dir and --root are mutually exclusive")
	}
	if opts.Dir != "" {
		return cmdApplyStaging(opts, cfg, target)
	}
	root := opts.Root
	if root == "" {
		root = "/"
	}
	if root == "/" && os.Geteuid() != 0 {
		return failJSON(opts, ExitPrecond, "apply to real system paths requires root; use --root <sandbox> for testing or run with sudo")
	}
	plan, renderDir, err := apply.Build(cfg, root, target)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	defer os.RemoveAll(renderDir)
	changed, unchanged := plan.Counts()
	if opts.Plan || opts.DryRun {
		return emitPlan(opts, plan, changed, unchanged, true)
	}
	changed, unchanged, err = plan.Apply(renderDir)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	return emit(opts, ExitOK, "ok", planData(plan, changed, unchanged),
		fmt.Sprintf("applied to %s: %d changed, %d unchanged (idempotent)", root, changed, unchanged))
}

// cmdApplyStaging is the Phase 0 apply behaviour: artifacts land in
// <dir>/<node-id>/<artifact>. Kept for tests and offline staging.
func cmdApplyStaging(opts options, cfg *config.Config, target render.RenderTarget) int {
	targetDir := opts.Dir
	tmp, err := os.MkdirTemp("", "ngpfi-render-*")
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	defer os.RemoveAll(tmp)
	written, err := render.RenderWithTarget(cfg, tmp, target)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	changed, unchanged := 0, 0
	for _, rel := range written {
		src := filepath.Join(tmp, rel)
		dst := filepath.Join(targetDir, rel)
		data, err := os.ReadFile(src)
		if err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		if existing, err := os.ReadFile(dst); err == nil && string(existing) == string(data) {
			unchanged++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		changed++
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"target": targetDir, "changed": changed, "unchanged": unchanged},
		fmt.Sprintf("applied to %s: %d changed, %d unchanged (idempotent)", targetDir, changed, unchanged))
}

// emitPlan renders a plan (with per-file diffs) to stdout / --json.
func emitPlan(opts options, plan *apply.Plan, changed, unchanged int, dry bool) int {
	verb := "plan"
	if dry {
		verb = "dry-run"
	}
	if opts.JSON {
		return emit(opts, ExitOK, "ok", planData(plan, changed, unchanged),
			fmt.Sprintf("%s: %d would change, %d unchanged (no writes)", verb, changed, unchanged))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "apply %s (root %s): %d would change, %d unchanged — no writes made\n", verb, plan.Root, changed, unchanged)
	for _, f := range plan.Files {
		fmt.Fprintf(&b, "  [%s] %s -> %s\n", f.Status, f.Artifact, f.Dest)
		if f.Diff != "" {
			b.WriteString(f.Diff)
		}
	}
	fmt.Print(b.String())
	return ExitOK
}

func planData(plan *apply.Plan, changed, unchanged int) map[string]interface{} {
	files := make([]map[string]interface{}, 0, len(plan.Files))
	for _, f := range plan.Files {
		files = append(files, map[string]interface{}{
			"node": f.Node, "artifact": f.Artifact, "destination": f.Dest,
			"status": string(f.Status), "diff": f.Diff,
		})
	}
	return map[string]interface{}{"root": plan.Root, "changed": changed, "unchanged": unchanged, "files": files}
}

func cmdRole(opts options, rest []string) int {
	if len(rest) < 3 || rest[0] != "set" {
		return failJSON(opts, ExitGeneric, "usage: ngpfi role set <node-id> <role>")
	}
	nodeID, role := rest[1], rest[2]
	validRoles := map[string]bool{"edge": true, "mesh_backbone": true, "gateway": true, "controller": true}
	if !validRoles[role] {
		return failJSON(opts, ExitValidation, fmt.Sprintf("invalid role %q (want edge|mesh_backbone|gateway|controller)", role))
	}
	path := defaultConfigPath(opts)
	if path == "" {
		return failJSON(opts, ExitPrecond, "no config found (use --config <file>); run `ngpfi init` first")
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	node := cfg.FindNode(nodeID)
	if node == nil {
		return failJSON(opts, ExitValidation, fmt.Sprintf("no node %q in %s", nodeID, path))
	}
	old := node.Role
	// Node IDs encode the role (en-/mbn-/gn-/cn- prefix, §5). Changing the
	// role therefore renames the node to the matching prefix; the rename is
	// refused if the target id already exists.
	rolePrefix := map[string]string{"edge": "en-", "mesh_backbone": "mbn-", "gateway": "gn-", "controller": "cn-"}
	suffix := nodeID
	if idx := strings.Index(nodeID, "-"); idx >= 0 {
		suffix = nodeID[idx+1:]
	}
	newID := rolePrefix[role] + suffix
	if newID != nodeID {
		if other := cfg.FindNode(newID); other != nil {
			return failJSON(opts, ExitValidation, fmt.Sprintf("cannot set role %q: node id would become %q, which already exists", role, newID))
		}
	}
	node.Role = role
	node.ID = newID
	// Re-marshal the typed config and re-validate before writing.
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	if _, _, err := config.LoadBytes(out, path); err != nil {
		node.Role = old
		node.ID = nodeID
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors},
				"role change would make the config invalid: "+ve.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	rename := ""
	if newID != nodeID {
		rename = fmt.Sprintf(", renamed %s -> %s", nodeID, newID)
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"node": newID, "old_id": nodeID, "old_role": old, "new_role": role},
		fmt.Sprintf("node %s: role %s -> %s%s (saved to %s)", nodeID, old, role, rename, path))
}

func cmdHealth(opts options) int {
	path := defaultConfigPath(opts)
	if path == "" {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"provisioned": false},
			"degraded: no config found — node is unprovisioned (run `ngpfi init`)")
	}
	cfg, _, err := config.Load(path)
	if err != nil {
		if ve, ok := err.(*config.ValidationError); ok {
			return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	nodes := make([]map[string]interface{}, 0, len(cfg.Nodes))
	for _, n := range cfg.Nodes {
		nodes = append(nodes, map[string]interface{}{"id": n.ID, "role": n.Role, "state": "unknown", "detail": "no agent protocol in Phase 0; node health aggregation lands with the controller plane (Phase 5)"})
	}
	return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"provisioned": true, "nodes": nodes},
		fmt.Sprintf("degraded: %d node(s) in config, health unknown (controller plane lands in Phase 5)", len(nodes)))
}

func cmdUplink(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi uplink status | ngpfi uplink failover <tier>")
	}
	switch rest[0] {
	case "status":
		return cmdUplinkStatus(opts)
	case "failover":
		return cmdUplinkFailover(opts, rest[1:])
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown uplink subcommand %q", rest[0]))
	}
}

func cmdUplinkStatus(opts options) int {
	if opts.Daemon {
		return failJSON(opts, ExitPrecond, "uplink prober daemon loop lands in Phase 2 (health probes + state machine wiring)")
	}
	st, _ := loadFailoverState(opts)
	tiers := []map[string]interface{}{}
	for _, t := range failover.AllTiers {
		health := "unknown"
		if st != nil {
			switch st.Health[t] {
			case failover.Up:
				health = "up"
			case failover.Down:
				health = "down"
			}
		}
		tiers = append(tiers, map[string]interface{}{
			"tier":   fmt.Sprintf("P%d", int(t)),
			"name":   failover.TierNames[t],
			"health": health,
		})
	}
	active := "P1"
	dtn := false
	if st != nil {
		active = fmt.Sprintf("P%d", int(st.Active))
		dtn = st.DTNEnabled
	}
	data := map[string]interface{}{"active": active, "tiers": tiers, "dtn_enabled": dtn, "state_persisted": st != nil}
	if st == nil {
		return emit(opts, ExitDegraded, "degraded", data,
			"degraded: no gateway uplink state yet — run on a provisioned gateway (Phase 2 daemon) or force a path with `ngpfi uplink failover <tier>`")
	}
	return emit(opts, ExitOK, "ok", data, fmt.Sprintf("active uplink: %s (DTN %v)", active, dtn))
}

func cmdUplinkFailover(opts options, rest []string) int {
	if opts.ActivateD {
		return failJSON(opts, ExitPrecond, "deadmesh activation lands in Phase 4 (activation policy + SOCKS5 bridge)")
	}
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi uplink failover <tier> [--sticky]")
	}
	tier, ok := failover.ParseTier(rest[0])
	if !ok {
		return failJSON(opts, ExitValidation, fmt.Sprintf("invalid tier %q (want p1|p2|p3|p4 or depin|tvws|cellular|lora)", rest[0]))
	}
	st := NewFailoverState()
	if existing, err := loadFailoverState(opts); err == nil && existing != nil {
		st = *existing
	}
	now := time.Now()
	ev := failover.Event{Kind: failover.ManualFailover, Tier: tier, At: now}
	if opts.Sticky && st.Override != nil {
		st.Override.Sticky = true
	}
	next, actions := failover.Transition(st, ev)
	if opts.Sticky && next.Override != nil {
		next.Override.Sticky = true
		next.Override.ExpiresAt = time.Time{} // sticky: no expiry
	}
	if err := saveFailoverState(opts, &next); err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	detail := fmt.Sprintf("manual failover to P%d (%s)", int(tier), failover.TierNames[tier])
	if opts.Sticky {
		detail += " — sticky (no expiry)"
	} else {
		detail += " — override expires in 1h"
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"active": fmt.Sprintf("P%d", int(next.Active)), "dtn_enabled": next.DTNEnabled, "actions": actions}, detail)
}

// NewFailoverState is the initial failover state (exported for tests).
func NewFailoverState() failover.State { return failover.NewState() }

func failoverStatePath(opts options) string {
	return filepath.Join(stateDir(opts), "failover-state.json")
}

func loadFailoverState(opts options) (*failover.State, error) {
	data, err := os.ReadFile(failoverStatePath(opts))
	if err != nil {
		return nil, err
	}
	var st failover.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if st.Health == nil || st.FailCount == nil || st.OKCount == nil {
		return nil, fmt.Errorf("corrupt failover state")
	}
	return &st, nil
}

func saveFailoverState(opts options, st *failover.State) error {
	dir := stateDir(opts)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(failoverStatePath(opts), data, 0o644)
}

func cmdMesh(opts options, rest []string) int {
	if len(rest) < 1 || rest[0] != "peers" {
		return failJSON(opts, ExitGeneric, "usage: ngpfi mesh peers")
	}
	peersPath := filepath.Join(stateDir(opts), "mesh-peers.json")
	data, err := os.ReadFile(peersPath)
	if err != nil {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"peers": []interface{}{}},
			"degraded: no mesh peers known — run on a provisioned MBN (mesh + overlay land in Phase 3)")
	}
	var peers interface{}
	if err := json.Unmarshal(data, &peers); err != nil {
		return failJSON(opts, ExitGeneric, fmt.Sprintf("corrupt mesh peers state: %v", err))
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"peers": peers}, "mesh peers loaded")
}

func cmdDTN(opts options, rest []string) int {
	if opts.Daemon {
		return failJSON(opts, ExitPrecond, "DTN queue daemon lands in Phase 4 (Bundle Protocol v7 service)")
	}
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi dtn queue | ngpfi dtn flush")
	}
	switch rest[0] {
	case "queue":
		qPath := filepath.Join(stateDir(opts), "dtn-queue.json")
		data, err := os.ReadFile(qPath)
		if err != nil {
			return failJSON(opts, ExitPrecond, "DTN service not installed (lands in Phase 4); nothing queued")
		}
		var q interface{}
		if err := json.Unmarshal(data, &q); err != nil {
			return failJSON(opts, ExitGeneric, fmt.Sprintf("corrupt DTN queue state: %v", err))
		}
		return emit(opts, ExitOK, "ok", map[string]interface{}{"queue": q}, "DTN queue loaded")
	case "flush":
		if _, err := os.Stat(filepath.Join(stateDir(opts), "dtn-queue.json")); err != nil {
			return failJSON(opts, ExitPrecond, "DTN service not installed (lands in Phase 4); nothing to flush")
		}
		return emit(opts, ExitOK, "ok", map[string]interface{}{"flushed": true}, "DTN flush requested (sync on next uplink-up event)")
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown dtn subcommand %q", rest[0]))
	}
}

func cmdServices(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi services list|start|stop [name]")
	}
	switch rest[0] {
	case "list":
		path := defaultConfigPath(opts)
		if path == "" {
			return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"services": []interface{}{}},
				"degraded: no config found — no services known (run `ngpfi init`)")
		}
		cfg, _, err := config.Load(path)
		if err != nil {
			if ve, ok := err.(*config.ValidationError); ok {
				return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
			}
			return failJSON(opts, ExitGeneric, err.Error())
		}
		var svcs []map[string]interface{}
		for _, n := range cfg.Nodes {
			for _, s := range n.Services {
				svcs = append(svcs, map[string]interface{}{"node": n.ID, "service": s, "state": "unknown"})
			}
		}
		if svcs == nil {
			svcs = []map[string]interface{}{}
		}
		return emit(opts, ExitOK, "ok", map[string]interface{}{"services": svcs},
			fmt.Sprintf("%d service(s) configured", len(svcs)))
	case "start", "stop":
		if len(rest) < 2 {
			return failJSON(opts, ExitGeneric, fmt.Sprintf("usage: ngpfi services %s <name>", rest[0]))
		}
		return failJSON(opts, ExitPrecond, fmt.Sprintf("service %q control needs the node runtime (docker for homedroid/podroid, proot-distro for termux) on the edge node; service plane files are installed by installers/install-edge.sh — see docs/deployment-guide.md", rest[1]))
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown services subcommand %q", rest[0]))
	}
}

func cmdLogs(opts options) int {
	if opts.Follow {
		return failJSON(opts, ExitPrecond, "log follow (-f) lands with the daemon log stream (Phase 2)")
	}
	logPath := filepath.Join(stateDir(opts), "ngpfi.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"lines": []interface{}{}},
			"degraded: no logs yet (log file appears once a daemon runs)")
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if opts.Layer != "" {
		var filtered []string
		for _, l := range lines {
			if strings.Contains(l, "layer="+opts.Layer) || strings.Contains(l, "["+opts.Layer+"]") {
				filtered = append(filtered, l)
			}
		}
		lines = filtered
	}
	if len(lines) > 50 {
		lines = lines[len(lines)-50:]
	}
	if !opts.JSON {
		for _, l := range lines {
			fmt.Println(l)
		}
		return ExitOK
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"lines": lines}, "")
}

func cmdDoctor(opts options) int {
	identity := "/var/lib/ngpfi/reticulum"
	if path := defaultConfigPath(opts); path != "" {
		if cfg, _, err := config.Load(path); err == nil && cfg.Security.Reticulum.IdentityPath != "" {
			identity = cfg.Security.Reticulum.IdentityPath
		}
	}
	rep := doctor.Run(identity)
	if opts.JSON {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
		return rep.ExitCode()
	}
	fmt.Printf("ngpfi doctor — %s (%s/%s)\n", rep.Hostname, rep.OS, rep.Arch)
	for _, c := range rep.Checks {
		fmt.Printf("  [%s] %s: %s\n", c.Severity, c.Name, c.Detail)
	}
	fmt.Printf("result: %d pass, %d warn, %d fail\n", rep.Passes, rep.Warnings, rep.Failures)
	return rep.ExitCode()
}

func writeIfChanged(path, content string) error {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == content {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func runtimeVersion() string {
	return strings.TrimPrefix(goVersion(), "go")
}
