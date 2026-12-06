// Package cli implements the `ngpfi` command surface (master prompt §6.1).
// Every command supports --json. Exit codes: 0 success, 1 generic error,
// 2 validation error, 3 precondition unmet, 4 degraded-but-running.
// Commands that depend on a later phase say so plainly and exit 3 instead
// of pretending to work.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"ngpfi/cli/internal/apply"
	"ngpfi/cli/internal/config"
	"ngpfi/cli/internal/controller"
	"ngpfi/cli/internal/daemon"
	"ngpfi/cli/internal/deadmesh"
	"ngpfi/cli/internal/doctor"
	"ngpfi/cli/internal/dtn"
	"ngpfi/cli/internal/failover"
	"ngpfi/cli/internal/mesh"
	"ngpfi/cli/internal/optimizer"
	"ngpfi/cli/internal/prober"
	"ngpfi/cli/internal/render"
	"ngpfi/cli/internal/routing"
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
	// Daemon options (Phase 2).
	Prober        string // sim | real (default real; NGPFI_PROBER)
	Routing       string // sim | ip (default ip; NGPFI_ROUTING)
	ProbeInterval int    // seconds; 0 = config default (30s)
	FaultInjector string // sim backend URL (NGPFI_FAULT_INJECTOR)
	MaxCycles     int    // daemon cycle cap; 0 = run until stopped (test/chaos only)
	// DTN / deadmesh options (Phase 4).
	Destination    string // --destination (dtn enqueue)
	Payload        string // --payload (dtn enqueue, inline bytes)
	PayloadFile    string // --payload-file (dtn enqueue, read from file)
	Priority       string // --priority (dtn enqueue; default bulk)
	Listen         string // --listen (deadmesh serve)
	MetricsAddr    string // --metrics-addr (daemon /metrics; "" = disabled)
	MetricsAddrSet bool   // --metrics-addr was given explicitly
	DeadmeshListen string // --deadmesh-listen (daemon bridge)
	FlushInterval  int    // --flush-interval seconds; 0 = 60s default
	// Controller options (Phase 5).
	Controller bool   // --controller (daemon controller loop + inventory/HA API)
	NodeID     string // --node-id (this host's node id; NGPFI_NODE_ID)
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
	case "controller":
		return cmdController(opts, rest)
	case "uplink":
		return cmdUplink(opts, rest)
	case "optimizer":
		return cmdOptimizer(opts, rest)
	case "daemon":
		return cmdDaemon(opts)
	case "mesh":
		return cmdMesh(opts, rest)
	case "dtn":
		return cmdDTN(opts, rest)
	case "deadmesh":
		return cmdDeadmesh(opts, rest)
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
		case a == "--prober" || strings.HasPrefix(a, "--prober="):
			v, err := takeValue("--prober")
			if err != nil {
				return opts, nil, err
			}
			opts.Prober = v
		case a == "--routing" || strings.HasPrefix(a, "--routing="):
			v, err := takeValue("--routing")
			if err != nil {
				return opts, nil, err
			}
			opts.Routing = v
		case a == "--probe-interval" || strings.HasPrefix(a, "--probe-interval="):
			v, err := takeValue("--probe-interval")
			if err != nil {
				return opts, nil, err
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n <= 0 {
				return opts, nil, fmt.Errorf("--probe-interval requires a positive number of seconds")
			}
			opts.ProbeInterval = n
		case a == "--fault-injector" || strings.HasPrefix(a, "--fault-injector="):
			v, err := takeValue("--fault-injector")
			if err != nil {
				return opts, nil, err
			}
			opts.FaultInjector = v
		case a == "--max-cycles" || strings.HasPrefix(a, "--max-cycles="):
			v, err := takeValue("--max-cycles")
			if err != nil {
				return opts, nil, err
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 0 {
				return opts, nil, fmt.Errorf("--max-cycles requires a non-negative number")
			}
			opts.MaxCycles = n
		case a == "--destination" || strings.HasPrefix(a, "--destination="):
			v, err := takeValue("--destination")
			if err != nil {
				return opts, nil, err
			}
			opts.Destination = v
		case a == "--payload" || strings.HasPrefix(a, "--payload="):
			v, err := takeValue("--payload")
			if err != nil {
				return opts, nil, err
			}
			opts.Payload = v
		case a == "--payload-file" || strings.HasPrefix(a, "--payload-file="):
			v, err := takeValue("--payload-file")
			if err != nil {
				return opts, nil, err
			}
			opts.PayloadFile = v
		case a == "--priority" || strings.HasPrefix(a, "--priority="):
			v, err := takeValue("--priority")
			if err != nil {
				return opts, nil, err
			}
			opts.Priority = v
		case a == "--listen" || strings.HasPrefix(a, "--listen="):
			v, err := takeValue("--listen")
			if err != nil {
				return opts, nil, err
			}
			opts.Listen = v
		case a == "--metrics-addr" || strings.HasPrefix(a, "--metrics-addr="):
			v, err := takeValue("--metrics-addr")
			if err != nil {
				return opts, nil, err
			}
			opts.MetricsAddr = v
			opts.MetricsAddrSet = true
		case a == "--deadmesh-listen" || strings.HasPrefix(a, "--deadmesh-listen="):
			v, err := takeValue("--deadmesh-listen")
			if err != nil {
				return opts, nil, err
			}
			opts.DeadmeshListen = v
		case a == "--flush-interval" || strings.HasPrefix(a, "--flush-interval="):
			v, err := takeValue("--flush-interval")
			if err != nil {
				return opts, nil, err
			}
			var n int
			if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n <= 0 {
				return opts, nil, fmt.Errorf("--flush-interval requires a positive number of seconds")
			}
			opts.FlushInterval = n
		case a == "--controller":
			opts.Controller = true
		case a == "--node-id" || strings.HasPrefix(a, "--node-id="):
			v, err := takeValue("--node-id")
			if err != nil {
				return opts, nil, err
			}
			opts.NodeID = v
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
  controller inventory      deployment inventory (nodes, mgmt IPs, HA pair)
  controller health         same as health
  controller alerts         firing alerts from alerts.json
  uplink status             per-tier state, active path, latency
  uplink failover <tier>    force path (expires after 1h unless --sticky)
  uplink status --daemon    run the health-probe daemon (same as daemon)
  daemon                    run the uplink prober + optimizer daemon
                            [--prober sim|real] [--routing sim|ip]
                            [--probe-interval N] [--fault-injector URL]
                            [--max-cycles N] (test/chaos only)
                            [--controller] [--node-id <id>]
                            [--metrics-addr <addr>] [--deadmesh-listen <addr>]
                            [--flush-interval N]
  optimizer status          NYC Wi-Fi optimizer: candidates, scores, selection
  optimizer portal-clear <network-id>
                            record that the operator cleared a captive portal
  mesh peers                BATMAN-adv + Reticulum peer table
                            (from mesh-peers.json / reticulum-peers.json,
                            or live batctl o on real hardware)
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
	// Warnings never fail validation; they are printed so the operator
	// sees them before deploying (e.g. portal auto-auth without a
	// credentials secret file, ADR-012).
	warns := config.Warnings(cfg)
	// Role-assignment warnings (Phase 5, ADR-029): no gateway, no
	// mesh_backbone in a multi-node deployment. Hard role errors are
	// already enforced by the schema + semantic checks, so
	// ValidateRoles returns no errors here for a loaded config — but
	// the call is the enforcement point, kept for completeness.
	roleWarns, roleErrs := controller.ValidateRoles(cfg)
	warns = append(warns, roleWarns...)
	if len(roleErrs) > 0 {
		return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": roleErrs},
			"INVALID: "+rest[0]+"\n  - "+strings.Join(roleErrs, "\n  - "))
	}
	data := map[string]interface{}{"nodes": len(cfg.Nodes), "path": rest[0]}
	msg := fmt.Sprintf("OK: %s is valid (%d node(s))", rest[0], len(cfg.Nodes))
	if len(warns) > 0 {
		data["warnings"] = warns
		msg += "\nwarnings:\n  - " + strings.Join(warns, "\n  - ")
	}
	return emit(opts, ExitOK, "ok", data, msg)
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

// cmdHealth aggregates node + uplink health from the daemon's state
// files (Phase 5, ADR-029): the local node from probe-state.json,
// remote nodes from the mesh peer table, never invented. Exit 0 when
// the deployment is ok, 4 when degraded, 3 when unprovisioned (no
// config and no state files at all — O-8).
func cmdHealth(opts options) int {
	path := defaultConfigPath(opts)
	var cfg *config.Config
	if path != "" {
		c, _, err := config.Load(path)
		if err != nil {
			if ve, ok := err.(*config.ValidationError); ok {
				return emit(opts, ExitValidation, "invalid", map[string]interface{}{"errors": ve.Errors}, ve.Error())
			}
			return failJSON(opts, ExitGeneric, err.Error())
		}
		cfg = c
	}
	localID := opts.NodeID
	if localID == "" {
		localID = os.Getenv("NGPFI_NODE_ID")
	}
	probeInterval := time.Duration(opts.ProbeInterval) * time.Second
	if probeInterval <= 0 {
		probeInterval = 30 * time.Second
	}
	rep := controller.Aggregate(stateDir(opts), cfg, localID, probeInterval)
	if !rep.Provisioned {
		// Unprovisioned only when there is no config AND no state
		// files at all; a config with no daemon state is degraded,
		// not unprovisioned (O-8).
		if _, err := os.Stat(filepath.Join(stateDir(opts), "probe-state.json")); os.IsNotExist(err) {
			if _, err := os.Stat(filepath.Join(stateDir(opts), "mesh-peers.json")); os.IsNotExist(err) {
				return emit(opts, ExitPrecond, "unprovisioned", map[string]interface{}{"provisioned": false, "nodes": []interface{}{}},
					"unprovisioned: no config and no daemon state — run `ngpfi init`")
			}
		}
	}
	nodes := make([]map[string]interface{}, 0, len(rep.Nodes))
	for _, n := range rep.Nodes {
		nodes = append(nodes, map[string]interface{}{"id": n.ID, "role": n.Role, "state": n.State, "detail": n.Detail, "last_seen": n.LastSeen})
	}
	data := map[string]interface{}{"provisioned": rep.Provisioned, "overall": rep.Overall, "nodes": nodes}
	if rep.Overall == "ok" {
		return emit(opts, ExitOK, "ok", data, fmt.Sprintf("ok: %d node(s), uplink healthy", len(nodes)))
	}
	return emit(opts, ExitDegraded, "degraded", data, fmt.Sprintf("degraded: %d node(s), overall %s", len(nodes), rep.Overall))
}

// cmdController implements `ngpfi controller inventory|health|alerts`
// (Phase 5, ADR-023): the controller plane's read surface without
// needing the daemon.
func cmdController(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi controller inventory | ngpfi controller health | ngpfi controller alerts")
	}
	switch rest[0] {
	case "inventory":
		path := defaultConfigPath(opts)
		if path == "" {
			return failJSON(opts, ExitPrecond, "controller inventory requires a config (use --config <file>)")
		}
		cfg, _, err := config.Load(path)
		if err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		inv := controller.BuildInventory(cfg)
		return emit(opts, ExitOK, "ok", inv, fmt.Sprintf("inventory: %d node(s) from %s", len(inv.Nodes), path))
	case "health":
		return cmdHealth(opts)
	case "alerts":
		firing, err := controller.ReadAlerts(stateDir(opts))
		if err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		if firing == nil {
			firing = []controller.FiringAlert{}
		}
		return emit(opts, ExitOK, "ok", map[string]interface{}{"firing": firing},
			fmt.Sprintf("alerts: %d firing", len(firing)))
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown controller subcommand %q", rest[0]))
	}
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
		return cmdDaemon(opts)
	}
	// Live data comes from the daemon's state files (probe-state.json
	// is authoritative; failover-state.json is the Phase 1 fallback).
	ps, _ := loadProbeState(opts)
	st, _ := loadFailoverState(opts)
	tiers := []map[string]interface{}{}
	for _, t := range failover.AllTiers {
		health := "unknown"
		latency := -1
		if ps != nil {
			if tp, ok := ps.Tiers[fmt.Sprintf("P%d", int(t))]; ok {
				health = tp.Health
				latency = tp.LatencyMs
			}
		} else if st != nil {
			switch st.Health[t] {
			case failover.Up:
				health = "up"
			case failover.Down:
				health = "down"
			}
		}
		tiers = append(tiers, map[string]interface{}{
			"tier": fmt.Sprintf("P%d", int(t)), "name": failover.TierNames[t],
			"health": health, "latency_ms": latency,
		})
	}
	active := "P1"
	dtn := false
	transitions := 0
	p1Source := "depin"
	var override interface{}
	if ps != nil {
		active, dtn, transitions, p1Source = ps.Active, ps.DTNEnabled, ps.Transitions, ps.P1Source
		override = ps.Override
	} else if st != nil {
		active = fmt.Sprintf("P%d", int(st.Active))
		dtn = st.DTNEnabled
		transitions = st.Transitions
		if st.Override != nil {
			override = map[string]interface{}{"tier": fmt.Sprintf("P%d", int(st.Override.Tier)), "sticky": st.Override.Sticky, "expires_at": st.Override.ExpiresAt}
		}
	}
	data := map[string]interface{}{
		"active": active, "p1_source": p1Source, "tiers": tiers,
		"dtn_enabled": dtn, "transitions": transitions, "override": override,
		"state_persisted": st != nil, "daemon_state": ps != nil,
	}
	if opt, err := loadOptimizerState(opts); err == nil && opt != nil {
		data["optimizer"] = map[string]interface{}{
			"enabled": opt.Enabled, "selected": opt.Selected,
			"selected_ssid": opt.SelectedSSID, "decision": opt.Decision,
			"portal_action_required": opt.PortalAction,
		}
	}
	if ps == nil && st == nil {
		return emit(opts, ExitDegraded, "degraded", data,
			"degraded: no gateway uplink state yet — run on a provisioned gateway (Phase 2 daemon) or force a path with `ngpfi uplink failover <tier>`")
	}
	msg := fmt.Sprintf("active uplink: %s (via %s, DTN %v, %d transition(s))", active, p1Source, dtn, transitions)
	if ps == nil {
		msg += " — no daemon probe state yet (run `ngpfi daemon` for live per-tier latency)"
	}
	if opt, err := loadOptimizerState(opts); err == nil && opt != nil && opt.Selected != "" {
		msg += fmt.Sprintf("\n  optimizer: %s (score %.1f)", opt.SelectedSSID, selectedScore(opt))
	}
	if opt, err := loadOptimizerState(opts); err == nil && opt != nil && opt.PortalAction != nil {
		msg += fmt.Sprintf("\n  portal action required: %s — %s", opt.PortalAction.SSID, opt.PortalAction.Action)
	}
	return emit(opts, ExitOK, "ok", data, msg)
}

func selectedScore(opt *optimizer.State) float64 {
	for _, c := range opt.Candidates {
		if c.ID == opt.Selected {
			return c.Score
		}
	}
	return 0
}

// probe-state.json as written by the daemon.
type probeStateFile struct {
	Active      string      `json:"active"`
	P1Source    string      `json:"p1_source"`
	Transitions int         `json:"transitions"`
	DTNEnabled  bool        `json:"dtn_enabled"`
	Override    interface{} `json:"override,omitempty"`
	Tiers       map[string]struct {
		Health    string `json:"health"`
		LatencyMs int    `json:"latency_ms"`
	} `json:"tiers"`
}

func loadProbeState(opts options) (*probeStateFile, error) {
	data, err := os.ReadFile(filepath.Join(stateDir(opts), "probe-state.json"))
	if err != nil {
		return nil, err
	}
	var ps probeStateFile
	if err := json.Unmarshal(data, &ps); err != nil {
		return nil, err
	}
	return &ps, nil
}

func loadOptimizerState(opts options) (*optimizer.State, error) {
	data, err := os.ReadFile(filepath.Join(stateDir(opts), "optimizer-state.json"))
	if err != nil {
		return nil, err
	}
	var st optimizer.State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func cmdUplinkFailover(opts options, rest []string) int {
	if opts.ActivateD {
		return cmdUplinkFailoverActivateDeadmesh(opts, rest)
	}
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi uplink failover <tier> [--sticky]")
	}
	tier, ok := failover.ParseTier(rest[0])
	if !ok {
		return failJSON(opts, ExitValidation, fmt.Sprintf("invalid tier %q (want p1|p2|p3|p4 or depin|tvws|cellular|lora)", rest[0]))
	}
	return cmdUplinkFailoverManual(opts, tier)
}

// cmdUplinkFailoverManual is the plain manual-failover path (shared by
// the normal command and the --activate-deadmesh entrypoint, which pins
// P4 first and then handles the bridge).
func cmdUplinkFailoverManual(opts options, tier failover.Tier) int {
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
	detail += " (the daemon applies it within one probe interval)"
	appendDaemonEvent(opts, "override-set", tier, detail)
	return emit(opts, ExitOK, "ok", map[string]interface{}{"active": fmt.Sprintf("P%d", int(next.Active)), "dtn_enabled": next.DTNEnabled, "actions": actions}, detail)
}

// cmdUplinkFailoverActivateDeadmesh implements the deadmesh unit's
// entrypoint: `ngpfi uplink failover p4 --activate-deadmesh` (ADR-021).
// It pins P4 (manual failover, same as the plain path), then polls up
// to 10 s for the daemon-managed bridge (deadmesh-state.json active).
// If no daemon manages the bridge, it serves in the foreground until
// SIGINT/SIGTERM — the unit file's Restart=always brings it back.
// The bridge refuses to start unless the failover state says P4.
func cmdUplinkFailoverActivateDeadmesh(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi uplink failover p4 --activate-deadmesh")
	}
	tier, ok := failover.ParseTier(rest[0])
	if !ok || tier != failover.P4 {
		return failJSON(opts, ExitValidation, "--activate-deadmesh only applies to p4 (the bridge is active only on P4, ADR-021)")
	}
	// Pin P4 first (the plain manual-failover path).
	code := cmdUplinkFailoverManual(opts, tier)
	if code != ExitOK {
		return code
	}
	// Poll for the daemon-managed bridge (10 s).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := deadmesh.ReadState(stateDir(opts)); err == nil && st.Active {
			return emit(opts, ExitOK, "ok", map[string]interface{}{"active": "P4", "deadmesh": "daemon-managed", "listening": st.Listening},
				fmt.Sprintf("deadmesh bridge active (daemon-managed) on %s", st.Listening))
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Foreground fallback: no daemon manages the bridge, so this
	// process serves it until stopped. The failover state says P4
	// (we just pinned it), so the policy check passes.
	listen := opts.Listen
	if listen == "" {
		listen = "127.0.0.1:1080"
	}
	srv, err := deadmesh.Start(deadmesh.Config{Listen: listen, StateDir: stateDir(opts)}, "P4")
	if err != nil {
		if err == deadmesh.ErrNotP4 {
			return failJSON(opts, ExitPrecond, "deadmesh refused: active tier is not P4")
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	fmt.Fprintf(os.Stderr, "ngpfi: deadmesh bridge listening on %s (foreground; no daemon manages it)\n", srv.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	srv.Stop()
	return ExitOK
}

// appendDaemonEvent appends one structured event to ngpfi.log so a
// manual override shows up in the same log stream as daemon events.
func appendDaemonEvent(opts options, event string, tier failover.Tier, detail string) {
	line, err := json.Marshal(map[string]interface{}{
		"ts": time.Now().UTC().Format(time.RFC3339), "layer": "l4-uplink",
		"event": event, "tier": fmt.Sprintf("P%d", int(tier)), "detail": detail,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(stateDir(opts), "ngpfi.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// cmdDaemon runs the uplink health-probe + optimizer daemon (Phase 2).
// Flags: --prober sim|real, --routing sim|ip, --probe-interval N,
// --fault-injector URL, --max-cycles N (test/chaos only), --config,
// --state-dir. Env fallbacks: NGPFI_PROBER, NGPFI_ROUTING,
// NGPFI_FAULT_INJECTOR, NGPFI_PROBE_INTERVAL_S. Phase 6 (ADR-031):
// NGPFI_API_TOKEN, when set, enables bearer-token auth on the API
// (GET /api/v1/health and /api/v1/openapi.yaml stay open as probes /
// public spec); the token is never logged or written anywhere.
func cmdDaemon(opts options) int {
	proberName := opts.Prober
	if proberName == "" {
		proberName = os.Getenv("NGPFI_PROBER")
	}
	if proberName == "" {
		proberName = "real"
	}
	routingName := opts.Routing
	if routingName == "" {
		routingName = os.Getenv("NGPFI_ROUTING")
	}
	if routingName == "" {
		routingName = "ip"
	}
	injector := opts.FaultInjector
	if injector == "" {
		injector = os.Getenv("NGPFI_FAULT_INJECTOR")
	}
	if injector == "" {
		injector = "http://127.0.0.1:8901"
	}
	interval := time.Duration(0)
	if opts.ProbeInterval > 0 {
		interval = time.Duration(opts.ProbeInterval) * time.Second
	} else if env := os.Getenv("NGPFI_PROBE_INTERVAL_S"); env != "" {
		var n int
		if _, err := fmt.Sscanf(env, "%d", &n); err == nil && n > 0 {
			interval = time.Duration(n) * time.Second
		}
	}

	cfgPath := opts.Config
	if cfgPath == "" {
		cfgPath = defaultConfigPath(opts)
	}
	// The optimizer scanner is built only when the config enables it.
	var scanner optimizer.Scanner
	if cfgPath != "" {
		if cfg, _, err := config.Load(cfgPath); err == nil && cfg.Uplink.Optimizer != nil && cfg.Uplink.Optimizer.Enabled {
			iface := cfg.Uplink.Optimizer.WiFiInterface
			if iface == "" {
				for _, n := range cfg.Nodes {
					if w, ok := n.Interfaces["wlan"]; ok {
						iface = w
						break
					}
				}
			}
			if proberName == "sim" {
				scanner = &optimizer.SimScanner{BaseURL: injector}
			} else {
				if iface == "" {
					return failJSON(opts, ExitPrecond, "optimizer enabled but no Wi-Fi client interface found (set uplink.optimizer.wifi_interface or a gateway interfaces.wlan entry)")
				}
				scanner = &optimizer.IWScanner{Interface: iface}
			}
		}
	}

	var pr prober.Prober
	switch proberName {
	case "sim":
		pr = &prober.SimProber{BaseURL: injector}
	case "real":
		rp := &prober.RealProber{}
		if err := rp.CheckTools(); err != nil {
			return failJSON(opts, ExitPrecond, fmt.Sprintf("real prober unavailable: %v", err))
		}
		pr = rp
	default:
		return failJSON(opts, ExitValidation, fmt.Sprintf("unknown prober %q (want sim|real)", proberName))
	}

	var rt routing.Driver
	switch routingName {
	case "sim":
		rt = &routing.ModelDriver{StateDir: stateDir(opts)}
	case "ip":
		if os.Geteuid() != 0 {
			fmt.Fprintln(os.Stderr, "ngpfi: WARNING: ip routing driver needs root (CAP_NET_ADMIN); route switches will fail and be logged — use --routing sim for testing, or run as root")
		}
		rt = &routing.IPDriver{}
	default:
		return failJSON(opts, ExitValidation, fmt.Sprintf("unknown routing driver %q (want sim|ip)", routingName))
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	lg := log.New(os.Stderr, "ngpfi-daemon: ", log.LstdFlags)
	// Phase 4 (ADR-022): /metrics defaults to 127.0.0.1:9100 (the
	// address rendered prometheus.yml scrapes). --metrics-addr or
	// NGPFI_METRICS_ADDR overrides; an empty value disables it.
	metricsAddr := "127.0.0.1:9100"
	if opts.MetricsAddrSet {
		metricsAddr = opts.MetricsAddr
	} else if env, ok := os.LookupEnv("NGPFI_METRICS_ADDR"); ok {
		metricsAddr = env
	}
	deadmeshListen := opts.DeadmeshListen
	if deadmeshListen == "" {
		deadmeshListen = os.Getenv("NGPFI_DEADMESH_LISTEN")
	}
	flushInterval := time.Duration(0)
	if opts.FlushInterval > 0 {
		flushInterval = time.Duration(opts.FlushInterval) * time.Second
	} else if env := os.Getenv("NGPFI_DTN_FLUSH_INTERVAL_S"); env != "" {
		var n int
		if _, err := fmt.Sscanf(env, "%d", &n); err == nil && n > 0 {
			flushInterval = time.Duration(n) * time.Second
		}
	}
	nodeID := opts.NodeID
	if nodeID == "" {
		nodeID = os.Getenv("NGPFI_NODE_ID")
	}
	// Phase 6 (ADR-031): the API token comes from the environment
	// only — never from the config file, never rendered, never
	// logged. Empty = no token auth (loopback-only binding is the
	// protection; doctor warns on a non-loopback bind without one).
	apiToken := os.Getenv("NGPFI_API_TOKEN")
	err := daemon.Run(ctx, daemon.Config{
		StateDir:         stateDir(opts),
		ConfigPath:       cfgPath,
		ProbeInterval:    interval,
		Prober:           pr,
		Scanner:          scanner,
		Routing:          rt,
		MaxCycles:        opts.MaxCycles,
		Logger:           lg,
		MetricsAddr:      metricsAddr,
		DeadmeshListen:   deadmeshListen,
		DTNFlushInterval: flushInterval,
		Controller:       opts.Controller,
		NodeID:           nodeID,
		APIToken:         apiToken,
	})
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	return ExitOK
}

// cmdOptimizer implements `ngpfi optimizer status|portal-clear`.
func cmdOptimizer(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi optimizer status | ngpfi optimizer portal-clear <network-id>")
	}
	switch rest[0] {
	case "status":
		return cmdOptimizerStatus(opts)
	case "portal-clear":
		return cmdOptimizerPortalClear(opts, rest[1:])
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown optimizer subcommand %q", rest[0]))
	}
}

func cmdOptimizerStatus(opts options) int {
	st, err := loadOptimizerState(opts)
	if err != nil {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"candidates": []interface{}{}},
			"degraded: no optimizer state yet — the daemon has not run with the optimizer enabled (see `ngpfi daemon`, docs/deployment-guide.md)")
	}
	cands := make([]map[string]interface{}, 0, len(st.Candidates))
	for _, c := range st.Candidates {
		cands = append(cands, map[string]interface{}{
			"id": c.ID, "ssid": c.SSID, "kind": string(c.Kind), "signal_dbm": c.SignalDBm,
			"latency_ms": c.LatencyMs, "loss_pct": c.LossPct, "bandwidth_kbps": c.BandwidthKbps,
			"portal": string(c.Portal), "score": c.Score, "eligible": c.Eligible, "reason": c.Reason,
		})
	}
	data := map[string]interface{}{
		"enabled": st.Enabled, "interface": st.Interface,
		"selected": st.Selected, "selected_ssid": st.SelectedSSID,
		"decision": st.Decision, "portal_action_required": st.PortalAction,
		"candidates": cands, "updated_at": st.UpdatedAt,
	}
	if !opts.JSON {
		var b strings.Builder
		fmt.Fprintf(&b, "optimizer: %s (interface %s)\n", map[bool]string{true: "enabled", false: "disabled"}[st.Enabled], st.Interface)
		if st.Selected != "" {
			fmt.Fprintf(&b, "selected: %s\n", st.SelectedSSID)
		}
		fmt.Fprintf(&b, "decision: %s\n", st.Decision)
		for _, c := range cands {
			fmt.Fprintf(&b, "  %-28s %-8s %4d dBm %4d ms %5.1f%% loss %6d kbps portal=%-8s score %5.1f %s\n",
				c["ssid"], c["kind"], c["signal_dbm"], c["latency_ms"], c["loss_pct"], c["bandwidth_kbps"], c["portal"], c["score"], map[bool]string{true: "eligible", false: "INELIGIBLE: " + c["reason"].(string)}[c["eligible"].(bool)])
		}
		if st.PortalAction != nil {
			fmt.Fprintf(&b, "portal action required: %s — %s\n", st.PortalAction.SSID, st.PortalAction.Action)
		}
		fmt.Print(b.String())
		return ExitOK
	}
	return emit(opts, ExitOK, "ok", data, "")
}

// cmdOptimizerPortalClear records that the operator completed a
// captive-portal authentication for a network. Sim backend: clears the
// modelled portal via the fault injector. Real backend: records the
// operator's attestation; the daemon re-verifies with the HTTP 204
// check before the network becomes eligible. Nothing is bypassed and
// no credentials are involved.
func cmdOptimizerPortalClear(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi optimizer portal-clear <network-id>")
	}
	id := rest[0]
	injector := opts.FaultInjector
	if injector == "" {
		injector = os.Getenv("NGPFI_FAULT_INJECTOR")
	}
	proberName := opts.Prober
	if proberName == "" {
		proberName = os.Getenv("NGPFI_PROBER")
	}
	if injector != "" || proberName == "sim" {
		if injector == "" {
			injector = "http://127.0.0.1:8901"
		}
		sc := &optimizer.SimScanner{BaseURL: injector}
		if err := sc.ClearPortal(context.Background(), id); err != nil {
			return failJSON(opts, ExitGeneric, fmt.Sprintf("portal-clear failed: %v", err))
		}
	} else {
		// Real backend: verify the portal is actually gone (204 check)
		// before recording the attestation.
		sc := &optimizer.IWScanner{}
		if st, err := sc.PortalState(context.Background(), id); err != nil {
			return failJSON(opts, ExitGeneric, fmt.Sprintf("portal check failed: %v", err))
		} else if st == optimizer.PortalPresent {
			return failJSON(opts, ExitPrecond, fmt.Sprintf("portal still present for %q — complete the authentication in a browser first, then re-run", id))
		}
	}
	// Record the operator attestation in portal-attestations.json
	// (audit trail; the daemon merges it into optimizer-state.json
	// every cycle and re-verifies eligibility). It lives in its own
	// file because the daemon rewrites optimizer-state.json each
	// cycle — writing the attestation there would race with it.
	atts := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(stateDir(opts), "portal-attestations.json")); err == nil {
		_ = json.Unmarshal(data, &atts)
	}
	atts[id] = time.Now().UTC().Format(time.RFC3339)
	data, _ := json.MarshalIndent(atts, "", "  ")
	if err := os.MkdirAll(stateDir(opts), 0o755); err == nil {
		_ = os.WriteFile(filepath.Join(stateDir(opts), "portal-attestations.json"), data, 0o644)
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"network": id, "portal": "cleared"},
		fmt.Sprintf("portal cleared for %s — the daemon re-verifies it on the next cycle; traffic routes only once it is eligible", id))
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
	// Real peer table (Phase 3, ADR-014): BATMAN-adv originators from
	// mesh-peers.json (sim / mesh collector) or live `batctl o`, merged
	// with Reticulum peers from reticulum-peers.json (RNS observer).
	// Stale entries are pruned at read time on the OGM purge window.
	st, err := mesh.Load(stateDir(opts))
	if err != nil {
		if errors.Is(err, mesh.ErrNoMeshState) {
			return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"peers": []interface{}{}},
				"degraded: "+err.Error())
		}
		return failJSON(opts, ExitGeneric, err.Error())
	}
	st.Prune(time.Now(), mesh.PurgeTimeout)
	peers := st.Peers()
	rows := make([]map[string]interface{}, 0, len(peers))
	for _, p := range peers {
		rows = append(rows, map[string]interface{}{
			"node_id": p.NodeID, "transport": p.Transport, "next_hop": p.NextHop,
			"tq": p.TQ, "hops": p.Hops, "direct": p.Direct,
			"gateway_advertised": p.Gateway, "source": p.Source,
			"last_seen": p.LastSeen.UTC().Format(time.RFC3339),
		})
	}
	data := map[string]interface{}{"observer": st.Observer, "peers": rows}
	if !opts.JSON {
		if len(rows) == 0 {
			fmt.Println("mesh peers: none known (mesh up but no neighbours heard yet, or all peers pruned)")
			return ExitOK
		}
		fmt.Printf("mesh peers (observer %s, %d peer(s)):\n", st.Observer, len(rows))
		fmt.Printf("  %-22s %-8s %-22s %3s %4s %-6s %-10s %s\n", "node", "transport", "next-hop", "tq", "hops", "direct", "source", "gateway")
		for _, p := range peers {
			gw := ""
			if p.Gateway {
				gw = "advertised"
			}
			fmt.Printf("  %-22s %-8s %-22s %3d %4d %-6v %-10s %s\n",
				p.NodeID, p.Transport, p.NextHop, p.TQ, p.Hops, p.Direct, p.Source, gw)
		}
		return ExitOK
	}
	return emit(opts, ExitOK, "ok", data, "")
}

// cmdDTN implements `ngpfi dtn` (Phase 4, ADR-019/020): the DTN
// Bundle Protocol v7 queue service. Subcommands:
//
//	queue [--json]   report depth per class, oldest age, bundles
//	enqueue --destination D --priority P (--payload S | --payload-file F)
//	flush            deliver queued bundles in priority order now
//	serve            standalone flush scheduler (loop; --daemon is an alias)
//	                 auto-flushes only while a failover-state.json exists
//	                 and says the active tier is not P4
//
// A missing store reads as an empty queue (exit 0); a corrupt snapshot
// with no WAL is exit 1. Enqueue is allowed outside P4 by design
// (operator/test path — the queue fills while the uplink is down and
// drains when it returns).
func cmdDTN(opts options, rest []string) int {
	if opts.Daemon {
		return cmdDTNServe(opts)
	}
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi dtn queue | ngpfi dtn enqueue --destination <d> [--priority <p>] (--payload <s> | --payload-file <f>) | ngpfi dtn flush | ngpfi dtn serve")
	}
	switch rest[0] {
	case "queue":
		return cmdDTNQueue(opts)
	case "enqueue":
		return cmdDTNEnqueue(opts)
	case "flush":
		return cmdDTNFlush(opts)
	case "serve":
		return cmdDTNServe(opts)
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown dtn subcommand %q", rest[0]))
	}
}

// cmdDTNQueue reports the queue: per-class depth, total, oldest
// bundle age, and the bundle list.
func cmdDTNQueue(opts options) int {
	st, err := dtn.Open(stateDir(opts))
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	stats, err := st.Stats()
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	bundles, err := st.List()
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	list := make([]map[string]interface{}, 0, len(bundles))
	for _, b := range bundles {
		list = append(list, map[string]interface{}{
			"id": b.ID, "destination": b.Destination, "priority": b.Priority,
			"bytes": b.Bytes, "queued_at": b.QueuedAt, "seq": b.Seq,
		})
	}
	data := map[string]interface{}{
		"total": stats.Total, "depth": stats.Depth,
		"oldest_id": stats.OldestID, "oldest_age_s": stats.OldestAgeS,
		"enqueued_total": stats.Enqueued, "flushed_total": stats.Flushed,
		"bundles": list,
	}
	if opts.JSON {
		return emit(opts, ExitOK, "ok", data, "")
	}
	if stats.Total == 0 {
		fmt.Println("DTN queue: empty")
		return ExitOK
	}
	fmt.Printf("DTN queue: %d bundle(s) — interactive %d, bulk %d, background %d; oldest %s (%.0fs)\n",
		stats.Total, stats.Depth[dtn.PriorityInteractive], stats.Depth[dtn.PriorityBulk], stats.Depth[dtn.PriorityBackground],
		stats.OldestID, stats.OldestAgeS)
	for _, b := range bundles {
		fmt.Printf("  %-10s %-11s %6d bytes -> %s\n", b.ID, b.Priority, b.Bytes, b.Destination)
	}
	return ExitOK
}

// cmdDTNEnqueue stores one bundle. The payload comes from --payload
// (inline) or --payload-file (read from disk); --priority defaults to
// bulk and must be a known class.
func cmdDTNEnqueue(opts options) int {
	if opts.Destination == "" {
		return failJSON(opts, ExitValidation, "dtn enqueue requires --destination <dtn-uri>")
	}
	priority := opts.Priority
	if priority == "" {
		priority = dtn.PriorityBulk
	}
	var payload []byte
	switch {
	case opts.PayloadFile != "":
		data, err := os.ReadFile(opts.PayloadFile)
		if err != nil {
			return failJSON(opts, ExitGeneric, fmt.Sprintf("cannot read payload file %s: %v", opts.PayloadFile, err))
		}
		payload = data
	case opts.Payload != "":
		payload = []byte(opts.Payload)
	default:
		return failJSON(opts, ExitValidation, "dtn enqueue requires --payload <bytes> or --payload-file <path>")
	}
	st, err := dtn.Open(stateDir(opts))
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	b, err := st.Enqueue(opts.Destination, priority, payload)
	if err != nil {
		return failJSON(opts, ExitValidation, err.Error())
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{
		"id": b.ID, "destination": b.Destination, "priority": b.Priority,
		"bytes": b.Bytes, "queued_at": b.QueuedAt, "seq": b.Seq,
	}, fmt.Sprintf("enqueued bundle %s (%d bytes, %s) -> %s", b.ID, b.Bytes, b.Priority, b.Destination))
}

// cmdDTNFlush delivers queued bundles now, in priority order, through
// the sink transport (handoff to the restored IP uplink, recorded in
// the delivery log). It stops at the first transport error; bundles
// already sent stay delivered, the rest stay queued.
func cmdDTNFlush(opts options) int {
	st, err := dtn.Open(stateDir(opts))
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	flushed, err := st.Flush(context.Background(), &dtn.SinkTransport{StateDir: stateDir(opts)})
	if err != nil {
		return failJSON(opts, ExitGeneric, fmt.Sprintf("flush stopped after %d bundle(s): %v", len(flushed), err))
	}
	ids := make([]string, 0, len(flushed))
	for _, b := range flushed {
		ids = append(ids, b.ID)
	}
	return emit(opts, ExitOK, "ok", map[string]interface{}{"flushed": len(flushed), "ids": ids},
		fmt.Sprintf("flushed %d bundle(s)", len(flushed)))
}

// cmdDTNServe runs the standalone flush scheduler: every interval it
// reads the failover state and flushes (timer / marker) when the
// active tier is not P4. With no failover-state.json it never
// auto-flushes (manual `dtn flush` still works); it just waits for
// SIGINT/SIGTERM.
func cmdDTNServe(opts options) int {
	st, err := dtn.Open(stateDir(opts))
	if err != nil {
		return failJSON(opts, ExitGeneric, err.Error())
	}
	interval := time.Duration(opts.FlushInterval) * time.Second
	if interval <= 0 {
		if env := os.Getenv("NGPFI_DTN_FLUSH_INTERVAL_S"); env != "" {
			var n int
			if _, err := fmt.Sscanf(env, "%d", &n); err == nil && n > 0 {
				interval = time.Duration(n) * time.Second
			}
		}
	}
	if interval <= 0 {
		interval = 60 * time.Second
	}
	svc := dtn.NewService(st, &dtn.SinkTransport{StateDir: stateDir(opts)}, interval)
	fmt.Fprintf(os.Stderr, "ngpfi: DTN flush scheduler running (interval %v; auto-flush only with failover state, never on P4)\n", interval)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	tick := func() {
		active := ""
		if fs, err := loadFailoverState(opts); err == nil && fs != nil {
			active = fmt.Sprintf("P%d", int(fs.Active))
		}
		if active == "" {
			return // no failover state: never auto-flush
		}
		if flushed, err := svc.Tick(ctx, active); err != nil {
			fmt.Fprintf(os.Stderr, "ngpfi: DTN flush tick failed: %v\n", err)
		} else if len(flushed) > 0 {
			fmt.Fprintf(os.Stderr, "ngpfi: DTN flush delivered %d bundle(s)\n", len(flushed))
		}
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-t.C:
			tick()
		}
	}
}

// cmdDeadmesh implements `ngpfi deadmesh status|serve` (ADR-021).
// serve refuses (exit 3) unless the failover state says P4.
func cmdDeadmesh(opts options, rest []string) int {
	if len(rest) < 1 {
		return failJSON(opts, ExitGeneric, "usage: ngpfi deadmesh status | ngpfi deadmesh serve [--listen <addr>]")
	}
	switch rest[0] {
	case "status":
		st, err := deadmesh.ReadState(stateDir(opts))
		if err != nil {
			return failJSON(opts, ExitGeneric, err.Error())
		}
		data := map[string]interface{}{
			"active": st.Active, "listening": st.Listening,
			"active_tier": st.ActiveTier, "sessions": st.Sessions,
			"started_at": st.StartedAt,
		}
		if opts.JSON {
			return emit(opts, ExitOK, "ok", data, "")
		}
		if !st.Active {
			fmt.Println("deadmesh: inactive (bridge runs only on P4)")
			return ExitOK
		}
		fmt.Printf("deadmesh: active on %s (tier %s, %d session(s))\n", st.Listening, st.ActiveTier, st.Sessions)
		return ExitOK
	case "serve":
		fs, err := loadFailoverState(opts)
		if err != nil || fs == nil {
			return failJSON(opts, ExitPrecond, "deadmesh serve refused: no failover state (bridge runs only on P4)")
		}
		if fmt.Sprintf("P%d", int(fs.Active)) != "P4" {
			return failJSON(opts, ExitPrecond, fmt.Sprintf("deadmesh serve refused: active tier is P%d — the bridge runs only on P4 (ADR-021)", int(fs.Active)))
		}
		listen := opts.Listen
		if listen == "" {
			listen = "127.0.0.1:1080"
		}
		srv, err := deadmesh.Start(deadmesh.Config{Listen: listen, StateDir: stateDir(opts)}, "P4")
		if err != nil {
			if err == deadmesh.ErrNotP4 {
				return failJSON(opts, ExitPrecond, "deadmesh refused: active tier is not P4")
			}
			return failJSON(opts, ExitGeneric, err.Error())
		}
		fmt.Fprintf(os.Stderr, "ngpfi: deadmesh bridge listening on %s (P4 only)\n", srv.Addr())
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		<-ctx.Done()
		srv.Stop()
		return ExitOK
	default:
		return failJSON(opts, ExitGeneric, fmt.Sprintf("unknown deadmesh subcommand %q", rest[0]))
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
	logPath := filepath.Join(stateDir(opts), "ngpfi.log")
	if opts.Follow {
		return cmdLogsFollow(opts, logPath)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"lines": []interface{}{}},
			"degraded: no logs yet (log file appears once a daemon runs)")
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if opts.Layer != "" {
		var filtered []string
		for _, l := range lines {
			if lineHasLayer(l, opts.Layer) {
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

func cmdLogsFollow(opts options, logPath string) int {
	// Print the tail, then stream appended lines until SIGINT.
	data, err := os.ReadFile(logPath)
	if err != nil {
		return emit(opts, ExitDegraded, "degraded", map[string]interface{}{"lines": []interface{}{}},
			"degraded: no logs yet (log file appears once a daemon runs)")
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if opts.Layer != "" {
		lines = filterLogLines(lines, opts.Layer)
	}
	if len(lines) > 50 {
		lines = lines[len(lines)-50:]
	}
	for _, l := range lines {
		fmt.Println(l)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	offset := int64(len(data))
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-ticker.C:
			f, err := os.Open(logPath)
			if err != nil {
				continue
			}
			info, err := f.Stat()
			if err != nil {
				f.Close()
				continue
			}
			if info.Size() < offset {
				offset = 0 // truncated/rotated
			}
			if info.Size() > offset {
				buf := make([]byte, info.Size()-offset)
				if _, err := f.ReadAt(buf, offset); err == nil {
					for _, l := range strings.Split(strings.TrimRight(string(buf), "\n"), "\n") {
						if l == "" {
							continue
						}
						if opts.Layer != "" && !lineHasLayer(l, opts.Layer) {
							continue
						}
						fmt.Println(l)
					}
					offset = info.Size()
				}
			}
			f.Close()
		}
	}
}

// lineHasLayer reports whether a log line belongs to a layer. Three
// forms exist in the wild: the daemon's structured JSON lines
// ({"layer":"l4-uplink",...} from appendDaemonEvent), plain
// "layer=<name>" text, and "[<name>]" bracketed lines. Phase 6 fix:
// the JSON form was silently missed by the --layer filter.
func lineHasLayer(l, layer string) bool {
	return strings.Contains(l, "layer="+layer) ||
		strings.Contains(l, "["+layer+"]") ||
		strings.Contains(l, "\"layer\":\""+layer+"\"")
}

func filterLogLines(lines []string, layer string) []string {
	var out []string
	for _, l := range lines {
		if lineHasLayer(l, layer) {
			out = append(out, l)
		}
	}
	return out
}

func cmdDoctor(opts options) int {
	identity := "/var/lib/ngpfi/reticulum"
	configNodes := 0
	hasConfig := false
	if path := defaultConfigPath(opts); path != "" {
		if cfg, _, err := config.Load(path); err == nil {
			hasConfig = true
			configNodes = len(cfg.Nodes)
			if cfg.Security.Reticulum.IdentityPath != "" {
				identity = cfg.Security.Reticulum.IdentityPath
			}
		}
	}
	rep := doctor.Run(identity)
	// Phase 5 controller checks (brief §1 task 8): appended after
	// the host checks, with the same exit-code mapping.
	for _, c := range doctor.RunControllerChecks(stateDir(opts), configNodes, hasConfig) {
		rep.AddCheck(c)
	}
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
