// tenfour: one binary for every device. `tenfour run` is the node;
// the other commands talk to a running node, or work offline if none is up.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tenfour/internal/api"
	"tenfour/internal/mesh"
)

var version = "dev"

const help = `tenfour — offline-first encrypted alert mesh

  tenfour init --account NAME --device NAME     start a new network on this device
  tenfour join CODE --device NAME [--account NAME]
  tenfour run [--ringer builtin|app|none]       run the node (keep this running)
  tenfour send TITLE [MESSAGE] [-p low|normal|high|critical] [--to NAME,NAME] [--strict] [--ttl HOURS]
  tenfour ack ALERT_ID [read|10-4]
  tenfour card                                  make the code card (one code per invite/removal);
                                                again later for a new card (needs 3 old codes)
  tenfour emergency setup '<code>' [--max 5] [--minutes 5]
                                                host the emergency link here (code from:
                                                tenfour invite --account emergency --sender)
  tenfour remove DEVICE-ID                      remove a device (asks for a card code)
  tenfour invite [--account NAME [--admin|--relay]] [--for ACCOUNT]
                                                invite another of your devices, or a new account
                                                (--relay: carries alerts, can never read them)
  tenfour status
  tenfour peer add HOST:PORT                    always try this address (relay, Tailscale IP)
  tenfour public-addr HOST:PORT                 address others can reach this device at
  tenfour ringer builtin|app|none               who makes noise on this device
  tenfour on-alert 'COMMAND'                    run a shell command on every alert
  tenfour webhook URL [--text]                  also send notices here (ntfy topic URL); --text
                                                lets alert titles leave the network ('' = off)
  tenfour watch NAME,NAME | all | none          devices to report when offline (default: Linux ones)
  tenfour install                               start at boot (launchd on macOS, systemd on Linux)
  tenfour version

  Options: --data DIR (default ~/.tenfour or $TENFOUR_HOME)`

type args struct {
	pos   []string
	flags map[string]string
}

func parse(a []string) args {
	r := args{flags: map[string]string{}}
	boolFlags := map[string]bool{"strict": true, "admin": true, "relay": true, "sender": true, "help": true, "text": true}
	for i := 0; i < len(a); i++ {
		s := a[i]
		switch {
		case s == "-p" && i+1 < len(a):
			i++
			r.flags["priority"] = a[i]
		case strings.HasPrefix(s, "--"):
			k := s[2:]
			if boolFlags[k] {
				r.flags[k] = "1"
			} else if i+1 < len(a) {
				i++
				r.flags[k] = a[i]
			}
		default:
			r.pos = append(r.pos, s)
		}
	}
	return r
}

func die(f string, a ...any) { fmt.Fprintf(os.Stderr, "error: "+f+"\n", a...); os.Exit(1) }

func dataDir(a args) string {
	if d := a.flags["data"]; d != "" {
		abs, _ := filepath.Abs(d)
		return abs
	}
	if d := os.Getenv("TENFOUR_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".tenfour")
}

var errNoDaemon = errors.New("no daemon")

// viaDaemon makes writes go through the running node so only one process
// ever appends to this device's log.
func viaDaemon(dir, path string, body any, out any) error {
	var id mesh.IdentityFile
	if b, err := os.ReadFile(filepath.Join(dir, "identity.json")); err != nil || json.Unmarshal(b, &id) != nil || id.DeviceID == "" {
		die("no identity in %s: run \"tenfour init\" or \"tenfour join\" first", dir)
	}
	var cfg mesh.Config
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		json.Unmarshal(b, &cfg)
	}
	if cfg.WebPort == 0 {
		cfg.WebPort = 47480
	}
	url := fmt.Sprintf("http://127.0.0.1:%d%s", cfg.WebPort, path)
	var req *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		req, _ = http.NewRequest("POST", url, bytes.NewReader(b))
		req.Header.Set("X-Tenfour", "1")
		req.Header.Set("content-type", "application/json")
	} else {
		req, _ = http.NewRequest("GET", url, nil)
	}
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req) // admin key stretching takes a moment on a Pi
	if err != nil {
		return errNoDaemon
	}
	defer res.Body.Close()
	if res.Header.Get("X-Tenfour-Device") != id.DeviceID {
		return errNoDaemon // something else (another node) is on that port
	}
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		var e struct{ Error string }
		json.Unmarshal(data, &e)
		return errors.New(e.Error)
	}
	return json.Unmarshal(data, out)
}

func offline(dir string) *mesh.Node {
	n, err := mesh.Open(dir, mesh.Options{Log: func(string) {}})
	if err != nil {
		die("%v", err)
	}
	return n
}

func main() {
	a := parse(os.Args[1:])
	dir := dataDir(a)
	if len(a.pos) == 0 || a.flags["help"] != "" {
		fmt.Println(help)
		return
	}
	cmd, pos := a.pos[0], a.pos[1:]
	f := a.flags

	switch cmd {
	case "version":
		fmt.Println("tenfour", version, runtime.GOOS+"/"+runtime.GOARCH)

	case "init":
		if f["account"] == "" || f["device"] == "" {
			die("need --account NAME and --device NAME")
		}
		if err := mesh.Init(dir, f["account"], f["device"]); err != nil {
			die("%v", err)
		}
		fmt.Printf("New network created. This device is %q in account %q (admin).\nData: %s\nNext: tenfour run\n", f["device"], f["account"], dir)

	case "join":
		if len(pos) == 0 || f["device"] == "" {
			die("need CODE and --device NAME")
		}
		if err := mesh.Join(dir, pos[0], f["device"], f["account"]); err != nil {
			die("%v", err)
		}
		fmt.Println(`Joined. Now run "tenfour run" — membership is confirmed once this device syncs with any member.`)

	case "run":
		lock := filepath.Join(dir, "run.lock")
		if b, err := os.ReadFile(lock); err == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 && pid != os.Getpid() {
				if p, err := os.FindProcess(pid); err == nil && p.Signal(syscall.Signal(0)) == nil {
					die("already running (pid %d)", pid)
				}
			}
		}
		os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o600)
		defer os.Remove(lock)
		peek := offline(dir)
		webURL := fmt.Sprintf("http://127.0.0.1:%d", peek.Config.WebPort)
		n, err := mesh.Open(dir, mesh.Options{Discovery: true, Ringer: f["ringer"], WebURL: webURL, Version: version})
		if err != nil {
			die("%v", err)
		}
		if err := n.Start("0.0.0.0"); err != nil {
			die("%v", err)
		}
		if _, err := api.Serve(n, n.Config.WebPort); err != nil {
			die("local API: %v", err)
		}
		ep := n.Config.EmergencyPort
		if ep == 0 {
			ep = 47481
		}
		if _, err := api.ServeEmergency(n, ep); err != nil { // 404s until "tenfour emergency setup"
			fmt.Fprintln(os.Stderr, "emergency page:", err)
		}
		fmt.Println(time.Now().Format(time.RFC3339), "open", webURL)
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		n.Stop()

	case "send":
		if len(pos) == 0 {
			die("need a TITLE")
		}
		req := mesh.AlertReq{Title: pos[0], Priority: f["priority"], Strict: f["strict"] != ""}
		if len(pos) > 1 {
			req.Message = pos[1]
		}
		if f["to"] != "" {
			for _, s := range strings.Split(f["to"], ",") {
				req.To = append(req.To, strings.TrimSpace(s))
			}
		}
		req.TTLHours, _ = strconv.ParseFloat(f["ttl"], 64)
		var r struct{ ID string }
		err := viaDaemon(dir, "/api/send", req, &r)
		if err == errNoDaemon {
			e, err2 := offline(dir).SendAlert(req)
			if err2 != nil {
				die("%v", err2)
			}
			r.ID, err = e.ID(), nil
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println("sent", r.ID)

	case "ack":
		if len(pos) == 0 {
			die("need ALERT_ID")
		}
		lvl := "10-4"
		if len(pos) > 1 {
			lvl = pos[1]
		}
		var ok map[string]any
		err := viaDaemon(dir, "/api/receipt", map[string]string{"id": pos[0], "level": lvl}, &ok)
		if err == errNoDaemon {
			err = offline(dir).SendReceipt(pos[0], lvl)
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println("ok")

	case "invite":
		body := map[string]any{"kind": "device"}
		if f["account"] != "" {
			role := "member"
			if f["admin"] != "" {
				role = "admin"
			} else if f["relay"] != "" {
				role = "relay"
			} else if f["sender"] != "" {
				role = "sender"
			}
			body = map[string]any{"kind": "account", "accountName": f["account"], "role": role}
		}
		if f["for"] != "" {
			body["forAccount"] = f["for"]
		}
		var r struct{ Code string }
		try := func() error {
			err := viaDaemon(dir, "/api/invite", body, &r)
			if err == errNoDaemon {
				c, _ := body["code"].(mesh.CardCode)
				r.Code, err = offline(dir).CreateInvite(body["kind"].(string), fmt.Sprint(body["role"]), f["account"], 72,
					mesh.InviteOpts{Code: c, ForAccount: f["for"]})
			}
			return err
		}
		err := try()
		if err != nil && strings.Contains(err.Error(), "card code required") {
			body["code"] = askCardCode(dir, nil)
			err = try()
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println(r.Code)
		extra := ""
		if f["account"] != "" {
			extra = fmt.Sprintf(" --account %q", f["account"])
		}
		fmt.Fprintf(os.Stderr, "\nOn the new device:  tenfour join <code> --device NAME%s\n", extra)

	case "card":
		// Make the code card (first time: on the device that created the network;
		// after that: anywhere, with 3 unused codes of the current card).
		var st struct {
			Me struct {
				Card     bool
				CardFree []int
			}
		}
		if err := viaDaemon(dir, "/api/state", nil, &st); err == errNoDaemon {
			v := offline(dir).View()
			st.Me.Card, st.Me.CardFree = v.Me.Card, v.Me.CardFree
		}
		var old []mesh.CardCode
		if st.Me.Card {
			fmt.Fprintf(os.Stderr, "A new card needs %d unused codes from the current one.\n", mesh.CardRotateCodes)
			for len(old) < mesh.CardRotateCodes {
				old = append(old, askCardCode(dir, old))
			}
		}
		var r struct{ Codes []string }
		err := viaDaemon(dir, "/api/card", map[string]any{"old": old}, &r)
		if err == errNoDaemon {
			r.Codes, err = offline(dir).NewCard(old)
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println("tenfour code card — keep it somewhere safe. Each code works once.")
		fmt.Println()
		for i, c := range r.Codes {
			fmt.Printf("  %2d   %s\n", i+1, c)
		}
		fmt.Println()
		fmt.Fprintln(os.Stderr, "These codes are not stored anywhere. Write them down or print them now.")
		fmt.Fprintln(os.Stderr, "Invites and removals now need one code each. Current devices stay members.")

	case "emergency":
		// tenfour emergency setup '<invite code>' [--max 5] [--minutes 5]
		// The invite comes from: tenfour invite --account emergency --sender
		if len(pos) < 2 || pos[0] != "setup" {
			die("usage: tenfour emergency setup '<invite code>' [--max 5] [--minutes 5]")
		}
		key := readSecret("Unlock key for the emergency page (10+ characters): ")
		if readSecret("Again: ") != key {
			die("keys don't match")
		}
		max, _ := strconv.Atoi(f["max"])
		mins, _ := strconv.Atoi(f["minutes"])
		var r struct{ Path string }
		err := viaDaemon(dir, "/api/emergency-setup", map[string]any{"code": pos[1], "key": key, "max": max, "minutes": mins}, &r)
		if err == errNoDaemon {
			r.Path, err = offline(dir).SetupEmergency(pos[1], key, max, mins)
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println("Emergency sender set up. Publish it with Tailscale Funnel:")
		fmt.Println()
		fmt.Println("  sudo tailscale funnel --bg 47481")
		fmt.Println()
		fmt.Println("Your link (keep it somewhere safe):")
		fmt.Printf("  https://<this machine's tailscale name>/e/%s/\n", r.Path)

	case "remove":
		if len(pos) < 1 {
			die("usage: tenfour remove DEVICE-ID")
		}
		var ok map[string]bool
		body := map[string]any{"device": pos[0]}
		err := viaDaemon(dir, "/api/revoke", body, &ok)
		if err != nil && strings.Contains(err.Error(), "card code required") {
			body["code"] = askCardCode(dir, nil)
			err = viaDaemon(dir, "/api/revoke", body, &ok)
		}
		if err == errNoDaemon {
			c, _ := body["code"].(mesh.CardCode)
			err = offline(dir).RevokeDevice(pos[0], c)
		}
		if err != nil {
			die("%v", err)
		}
		fmt.Println("removed")

	case "status":
		var v mesh.View
		if err := viaDaemon(dir, "/api/state", nil, &v); err == errNoDaemon {
			v = offline(dir).View()
		} else if err != nil {
			die("%v", err)
		}
		note := ""
		if !v.Me.Member {
			note = " (not confirmed yet — needs to sync)"
		}
		fmt.Printf("me: %s / %s%s   linked to %d device(s)\n", v.Me.AccountName, v.Me.DeviceName, note, len(v.Linked))
		for _, ac := range v.Accounts {
			fmt.Printf("\n%s [%s]\n", ac.Name, ac.Role)
			for _, d := range ac.Devices {
				mark := "○"
				if d.Revoked {
					mark = "✗"
				} else if d.Online {
					mark = "●"
				}
				me := ""
				if d.Me {
					me = " (this device)"
				}
				fmt.Printf("  %s %s%s  %s\n", mark, d.Name, me, d.ID)
			}
		}
		fmt.Println("\nrecent alerts:")
		for i, al := range v.Alerts {
			if i == 10 {
				break
			}
			fmt.Printf("  [%s] %s — %s/%s  id=%s\n    ", al.Priority, al.Title, al.From.Account, al.From.DeviceName, al.ID)
			for _, r := range al.Receipts {
				fmt.Printf("%s:%s  ", r.DeviceName, r.Level)
			}
			fmt.Println()
		}

	case "peer":
		if len(pos) < 2 || pos[0] != "add" || !strings.Contains(pos[1], ":") {
			die("usage: tenfour peer add HOST:PORT")
		}
		n := offline(dir)
		for _, p := range n.Config.Peers {
			if p == pos[1] {
				fmt.Println("already there")
				return
			}
		}
		n.Config.Peers = append(n.Config.Peers, pos[1])
		n.SaveConfig()
		fmt.Println("added (restart the node to apply)")

	case "public-addr", "ringer", "on-alert", "webhook", "watch":
		n := offline(dir)
		v := ""
		if len(pos) > 0 {
			v = pos[0]
		}
		switch cmd {
		case "public-addr":
			n.Config.PublicAddr = v
		case "ringer":
			if v != "builtin" && v != "app" && v != "none" {
				die("ringer must be builtin, app or none")
			}
			n.Config.Ringer, n.Config.Alarm = v, nil
		case "on-alert":
			n.Config.OnAlert = v
		case "webhook":
			n.Config.Webhook, n.Config.WebhookText = v, v != "" && f["text"] != ""
		case "watch":
			n.Config.Watch = nil
			if v != "" {
				n.Config.Watch = strings.Split(v, ",")
			}
		}
		n.SaveConfig()
		fmt.Println("saved (restart the node to apply)")

	case "install":
		install(dir)

	default:
		fmt.Println(help)
		os.Exit(1)
	}
}

func install(dir string) {
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		plist := filepath.Join(home, "Library/LaunchAgents/com.tenfour.node.plist")
		x := func(s string) string { return strings.NewReplacer("&", "&amp;", "<", "&lt;").Replace(s) }
		content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.tenfour.node</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string><string>--data</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, x(exe), x(dir), x(filepath.Join(dir, "tenfour.log")), x(filepath.Join(dir, "tenfour.log")))
		if err := os.WriteFile(plist, []byte(content), 0o644); err != nil {
			die("%v", err)
		}
		fmt.Printf("wrote %s\nload it with:  launchctl bootstrap gui/$(id -u) %s\n", plist, plist)
	case "linux":
		user := os.Getenv("SUDO_USER") // run as the real user, not root, under sudo
		if user == "" {
			user = os.Getenv("USER")
		}
		unit := fmt.Sprintf(`[Unit]
Description=tenfour alert mesh node
After=network-online.target
Wants=network-online.target

[Service]
User=%s
ExecStart=%s run --data %s
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`, user, exe, dir)
		path := "/etc/systemd/system/tenfour.service"
		if err := os.WriteFile(path, []byte(unit), 0o644); err != nil {
			fmt.Printf("Could not write %s (%v). Save this as that file with sudo:\n\n%s\nthen: sudo systemctl enable --now tenfour\n", path, err, unit)
			return
		}
		fmt.Printf("wrote %s\nthen: sudo systemctl daemon-reload && sudo systemctl enable --now tenfour\n", path)
	case "windows":
		// Run at logon in the user's session (needed for notifications),
		// hidden, restarting if it ever exits.
		if d := filepath.Join(filepath.Dir(exe), "tenfourd.exe"); fileExists(d) {
			exe = d // windowless build: no console window
		}
		ps := fmt.Sprintf(`$a=New-ScheduledTaskAction -Execute '%s' -Argument 'run --data "%s"';`+
			`$t=New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME;`+
			`$s=New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit 0 -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -Hidden;`+
			`Register-ScheduledTask -TaskName 'tenfour' -Action $a -Trigger $t -Settings $s -Force | Out-Null;`+
			`Start-ScheduledTask -TaskName 'tenfour'`, exe, dir)
		out, err := exec.Command("powershell", "-NoProfile", "-Command", ps).CombinedOutput()
		if err != nil {
			die("could not register scheduled task: %v\n%s", err, out)
		}
		fmt.Println("installed: scheduled task 'tenfour' runs at logon and is running now")
	default:
		die("install supports macOS, Linux and Windows")
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// askCardCode asks for one card code, a random unused one (not in skip).
func askCardCode(dir string, skip []mesh.CardCode) mesh.CardCode {
	var free []int
	var st struct{ Me struct{ CardFree []int } }
	if viaDaemon(dir, "/api/state", nil, &st) == errNoDaemon {
		st.Me.CardFree = offline(dir).View().Me.CardFree
	}
	for _, n := range st.Me.CardFree {
		taken := false
		for _, c := range skip {
			taken = taken || c.N == n
		}
		if !taken {
			free = append(free, n)
		}
	}
	if len(free) == 0 {
		die("no unused codes left on the card")
	}
	n := free[rand.IntN(len(free))]
	return mesh.CardCode{N: n, Code: readSecret(fmt.Sprintf("Code card #%d: ", n))}
}

var stdin = bufio.NewReader(os.Stdin)

// readSecret reads a line from the terminal without echoing it.
func readSecret(prompt string) string {
	fmt.Fprint(os.Stderr, prompt)
	if runtime.GOOS != "windows" {
		c := exec.Command("stty", "-echo")
		c.Stdin = os.Stdin
		if c.Run() == nil {
			defer func() {
				r := exec.Command("stty", "echo")
				r.Stdin = os.Stdin
				r.Run()
				fmt.Fprintln(os.Stderr)
			}()
		}
	}
	line, _ := stdin.ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}
