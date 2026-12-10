package mesh

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

// Built-in ringer, for devices without the Mac app (headless Mac, Linux, Pi).
// On a Mac running Tenfour.app the core uses ringer "app" and the app does
// the alarming natively instead.

var sounds = map[string]string{"normal": "Glass", "high": "Sosumi", "critical": "Sosumi"}

func builtinRing(alertID, priority, title, message, from string, repeat bool, webURL, onAlert string) {
	sub := "from " + from
	if repeat {
		sub += " (repeat)"
	}
	t := title
	if priority == "critical" {
		t = "🚨 " + title
	}
	run := func(name string, args ...string) { _ = exec.Command(name, args...).Start() }
	switch runtime.GOOS {
	case "darwin":
		snd := sounds[priority]
		if snd == "" {
			snd = "Glass"
		}
		script := "display notification (item 2 of argv) with title (item 1 of argv) subtitle (item 3 of argv)"
		if priority != "low" {
			script += " sound name (item 4 of argv)"
		}
		run("osascript", "-e", "on run argv", "-e", script, "-e", "end run", t, message, sub, snd)
		times := map[string]int{"high": 2, "critical": 3}[priority]
		if times > 0 {
			run("/bin/sh", "-c", fmt.Sprintf(`for i in $(seq %d); do afplay "$1"; done`, times), "sh", "/System/Library/Sounds/"+snd+".aiff")
		}
		if priority == "critical" {
			run("say", "Critical alert. "+title)
		}
		if (priority == "high" || priority == "critical") && !repeat && webURL != "" {
			run("open", webURL+"/#alert="+alertID)
		}
	case "windows":
		// Toast notification through PowerShell (built into Windows 10/11),
		// plus beeps for high/critical. Text goes in via environment
		// variables, never into the script source.
		beeps := map[string]int{"high": 3, "critical": 6}[priority]
		ps := `$ErrorActionPreference='SilentlyContinue';` +
			`[Windows.UI.Notifications.ToastNotificationManager,Windows.UI.Notifications,ContentType=WindowsRuntime]>$null;` +
			`$x=[Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02);` +
			`$t=$x.GetElementsByTagName('text');$t.Item(0).AppendChild($x.CreateTextNode($env:TF_T))>$null;$t.Item(1).AppendChild($x.CreateTextNode($env:TF_B))>$null;` +
			`if($env:TF_URGENT -eq '1'){$x.DocumentElement.SetAttribute('scenario','reminder')};` +
			`$n=[Windows.UI.Notifications.ToastNotification]::new($x);` +
			`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe').Show($n);` +
			`for($i=0;$i -lt [int]$env:TF_BEEPS;$i++){[console]::beep(1200,350);Start-Sleep -m 150}`
		urgent := "0"
		if priority == "high" || priority == "critical" {
			urgent = "1"
		}
		cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", ps)
		cmd.Env = append(os.Environ(), "TF_T="+t, "TF_B="+message+"\n"+sub, "TF_URGENT="+urgent, fmt.Sprintf("TF_BEEPS=%d", beeps))
		_ = cmd.Start()
		go cmd.Wait()
	case "linux":
		u := "normal"
		if priority == "high" || priority == "critical" {
			u = "critical"
		}
		run("notify-send", "-u", u, t, message+"\n"+sub)
	}
	if onAlert != "" {
		cmd := exec.Command("/bin/sh", "-c", onAlert)
		r := "0"
		if repeat {
			r = "1"
		}
		cmd.Env = append(os.Environ(), "TENFOUR_ID="+alertID, "TENFOUR_PRIORITY="+priority, "TENFOUR_TITLE="+title,
			"TENFOUR_MESSAGE="+message, "TENFOUR_FROM="+from, "TENFOUR_REPEAT="+r)
		_ = cmd.Start()
		go cmd.Wait()
	}
}
