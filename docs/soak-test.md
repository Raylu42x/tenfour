# Soak test (before retiring Beacon and ntfy)

Run tenfour **alongside** Beacon and ntfy for 2 weeks. Send the important things through both. Tick each item when it has happened at least once and tenfour behaved.

## Alarm checks (do once, with someone at the Mac)

- [ ] normal, high and critical from the rpi (`tenfour send "test" -p critical`) at the Mac: notification, corner pop-up, sound every 20 s
- [ ] critical while away from the Mac (2 min idle): red screen, sound
- [ ] "10-4" from the notification button; sender sees it
- [ ] critical left unread for 5 min: sender is told "Nobody has read"
- [ ] Windows PC: toast and beeps
- [ ] emergency link from a phone on mobile data: unlock, send, see receipts, Terminate

## Things that must happen on their own

- [ ] Mac sleeps overnight: alerts sent meanwhile arrive on wake
- [ ] Mac changes Wi-Fi (home, phone hotspot, elsewhere): reconnects within a minute
- [ ] rpi reboots: back and linked without anyone touching it
- [ ] rpi unplugged for 30+ min: "rpi is offline", then "rpi is back"
- [ ] VPS restarts: Mac and rpi relink
- [ ] Tailscale down on the Mac: LAN still links to the rpi at home
- [ ] VPS down: Mac and rpi still reach each other at home
- [ ] a script sends 30 alerts in a row: a few alarms plus "N more alerts", not 30 sounds
- [ ] no "Clocks disagree" notices (or they explain themselves)

## Every few days

- [ ] `tenfour status` on each device: all linked, same membership
- [ ] On the network: all devices online, no clock warnings
- [ ] Log size: `du -sh ~/.tenfour/log` (and on the Pi and VPS) stays small
- [ ] Nothing in the logs that looks like an error loop (`~/.tenfour/tenfour.log`; `journalctl -u tenfour` on Linux)

## Retire Beacon when

Every box above is ticked, and nothing tenfour missed showed up only through Beacon or ntfy.
