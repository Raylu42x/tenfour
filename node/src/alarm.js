// Makes noise on this device. Escalates by priority:
//   low      silent notification
//   normal   notification + sound
//   high     notification + loud sound x2 + opens the tenfour page
//   critical notification + loud sound x3 + spoken alert + opens the page,
//            repeated by the node every 20s until someone on this device marks it read
// Sounds and speech play through afplay/say, which still make noise when a
// Focus mode hides the notification banner.
import { execFile, spawn } from 'node:child_process';
import os from 'node:os';

const SOUNDS = { normal: 'Glass', high: 'Sosumi', critical: 'Sosumi' };

export class Alarm {
  constructor({ enabled = true, webUrl = null, onAlert = null, log = () => {} } = {}) {
    Object.assign(this, { enabled, webUrl, onAlert, log });
  }

  ring(alert, content, { repeat = false } = {}) {
    const p = content.priority || 'normal';
    this.log(`ALERT [${p}] ${content.title}: ${content.message || ''}`);
    if (!this.enabled) return;
    const title = `${p === 'critical' ? '🚨 ' : ''}${content.title}`;
    const subtitle = `from ${content.fromName || 'unknown'}${repeat ? ' (repeat)' : ''}`;
    const run = (cmd, args) => execFile(cmd, args, { timeout: 60_000 }, () => {});

    if (os.platform() === 'darwin') {
      run('osascript', ['-e', 'on run argv', '-e',
        'display notification (item 2 of argv) with title (item 1 of argv) subtitle (item 3 of argv)' + (p === 'low' ? '' : ' sound name (item 4 of argv)'),
        '-e', 'end run', title, content.message || '', subtitle, SOUNDS[p] || 'Glass']);
      const loud = `/System/Library/Sounds/${SOUNDS[p] || 'Glass'}.aiff`;
      const times = p === 'critical' ? 3 : p === 'high' ? 2 : 0;
      if (times) run('/bin/sh', ['-c', `for i in $(seq ${times}); do afplay "$1"; done`, 'sh', loud]);
      if (p === 'critical') run('say', [`Critical alert. ${content.title}`]);
      if ((p === 'high' || p === 'critical') && !repeat && this.webUrl) run('open', [`${this.webUrl}/#alert=${alert.id}`]);
    } else if (os.platform() === 'linux') {
      run('notify-send', ['-u', p === 'critical' || p === 'high' ? 'critical' : 'normal', title, `${content.message || ''}\n${subtitle}`]);
      if (p !== 'low') process.stdout.write('\x07');
    } else {
      process.stdout.write('\x07');
    }

    // Optional user hook (e.g. flash lights). Values are passed as environment
    // variables, never interpolated into the command line.
    if (this.onAlert) {
      spawn('/bin/sh', ['-c', this.onAlert], {
        stdio: 'ignore', detached: true,
        env: { ...process.env, TENFOUR_ID: alert.id, TENFOUR_PRIORITY: p, TENFOUR_TITLE: content.title, TENFOUR_MESSAGE: content.message || '', TENFOUR_FROM: content.fromName || '', TENFOUR_REPEAT: repeat ? '1' : '0' },
      }).unref();
    }
  }
}
