# 0008: Guards (escalation, watchdog, clocks, flood control) and pruning

**Decided:** Each node watches for problems and raises *notices*: local messages that are never synced. The built-in ringer shows them, the Mac app shows them (notification, plus a list on "On the network"), and an optional webhook gets them (`tenfour webhook URL`, ntfy publish format).

| Guard | Rule |
|---|---|
| Unread | A critical alert nobody has *read* after `escalateMinutes` (5), a high one after 3x that. The sender's device shows a notice. Any device that can read the alert and has a webhook calls it. |
| Watchdog | A watched device with no fresh presence for `watchdogMinutes` (30): "rpi is offline", and "rpi is back" later. Default watch list: devices running Linux. Not judged for 30 min after start or wake-up. If this device has no links at all, it reports "cut off" once instead of everyone being offline. |
| Clocks | Clock difference is measured from presence. 2 min or more gives a notice, and the device shows it on "On the network". Membership entries (join, invite, revoke, card) dated more than 10 min ahead are refused until their time comes. |
| Flood | Sending: 20 alerts a minute and 300 an hour per device. Receiving: at most 6 first-time alarms a minute (core and Mac app), then one "N more alerts". Repeating alarms: one sound per round, the most urgent first. |

**Pruning:** an expired alert becomes a stub (author, seq, id, prev, `pruned: true`) after 7 days, or 90 days for high and critical ones. Expiry counts as at most 30 days after sending. Its receipts go with it. If the log passes `maxLogMB` (50), expired alerts in their grace period go first, oldest first. Unexpired alerts, membership entries and each device's first entry are never pruned. The chain still checks, because a stub keeps id and prev. Pruned stubs are never requested from peers, and a full copy offered later is refused.

**Why:**
- *Local notices, not alerts:* if each device sent an alert saying "rpi is offline", you'd get one per device. Notices also work on relays, which may not send alerts.
- *Watch Linux by default:* laptops sleep all the time, and saying so would be noise. `tenfour watch all` changes that.
- *Refuse only future membership entries:* membership order decides who's in and which card code counts, so it matters. Refusing *alerts* from a device with a wrong clock would mean missed alarms, which is worse than a wrong time on screen.
- *Escalation by readers:* the VPS can't read alerts (relay), so it can't know they're critical. Put the webhook on an always-on device that receives alerts, like the Pi. The VPS is still good for the watchdog webhook.

**Rejected:**
- *Escalating through new synced entries:* every device would need to agree who escalates, which adds complexity for little gain, since recipients already nag locally.
- *Rate-limiting incoming entries:* a refused entry is offered again on every sync, so limiting what's shown is better than limiting what's stored.
- *Deleting entries outright:* that breaks hash chains and "have" counts, so peers would resend everything.
