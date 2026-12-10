import AppKit
import IOKit.pwr_mgt
import SwiftUI
import UserNotifications

/// Decides how loud to be, per priority and whether you're at the Mac:
///
///   low       menu bar count only
///   normal    notification
///   high      notification + sound; if you're away: red screen
///   critical  if you're here: corner pop-up + repeating sound
///             if you're away: red screen + repeating sound
///
/// "Away" = no keyboard/mouse input for `idleSeconds`. When locked, macOS
/// won't let anything draw over the lock screen, so it's sound + notification.
@MainActor
final class Alarm: NSObject, UNUserNotificationCenterDelegate {
    static let shared = Alarm()

    @AppStorage("idleSeconds") var idleSeconds: Double = 120

    private var handled = Set<String>()       // alerts we've already announced
    private var lastSound: [String: Date] = [:]
    private var handledNotices = Set<String>()
    private var announced: [Date] = []          // first-time announcements, last minute
    private let announcePerMinute = 6
    private var overlays: [NSWindow] = []
    private var popup: NSPanel?
    private var tick: Timer?
    private var current: [AlertView] = []
    var openMain: () -> Void = {}

    func setup() {
        let c = UNUserNotificationCenter.current()
        c.delegate = self
        c.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
        let ack = UNNotificationAction(identifier: "ack", title: "10-4", options: [])
        let read = UNNotificationAction(identifier: "read", title: "Mark read", options: [])
        c.setNotificationCategories([UNNotificationCategory(identifier: "alert", actions: [ack, read], intentIdentifiers: [])])
        tick = Timer.scheduledTimer(withTimeInterval: 5, repeats: true) { _ in
            Task { @MainActor in self.reevaluate() }
        }
    }

    // MARK: input from Core

    func update(_ s: StateView) {
        current = s.alerts.filter { !$0.mine && !$0.expired }
        // A flood (runaway script, many alerts at once) gets a few
        // announcements, then one summary, instead of a wall of sound.
        announced.removeAll { $0.timeIntervalSinceNow < -60 }
        var skipped = 0
        for a in current.reversed() where !handled.contains(a.id) {
            handled.insert(a.id)
            guard levelOrder.firstIndex(of: a.myLevel) ?? 0 < 2 else { continue } // already shown before
            if announced.count < announcePerMinute || a.priority == "critical" && announced.count < announcePerMinute * 2 {
                announced.append(Date())
                announce(a)
            } else {
                skipped += 1
            }
            Core.shared.receipt(a.id, "shown")
        }
        if skipped > 0 {
            post(id: "flood-\(Date().timeIntervalSince1970)", title: "\(skipped) more alerts",
                 body: "They arrived too fast to announce each one. Open tenfour to see them.", urgent: false)
        }
        for nt in s.notices ?? [] where !handledNotices.contains(nt.id) {
            handledNotices.insert(nt.id)
            if nt.date.timeIntervalSinceNow > -600 { // don't replay old ones when the app starts
                post(id: nt.id, title: nt.title, body: nt.message, urgent: nt.priority == "high" || nt.priority == "critical")
            }
        }
        reevaluate()
    }

    private func announce(_ a: AlertView) {
        switch a.priority {
        case "low":
            break
        case "normal":
            notify(a, sound: true)
        case "high":
            notify(a, sound: true)
            playSound(a)
        case "critical":
            notify(a, sound: true)
            playSound(a)
            if !isAway && !isLocked { showPopup(a) }
        default:
            notify(a, sound: true)
        }
    }

    /// Runs every 5s and on every change: red screen, repeats, cleanup.
    func reevaluate() {
        let urgent = current.filter { $0.isUrgent && $0.unread }
        let critical = urgent.filter { $0.priority == "critical" }

        // Red screen when you're away and something urgent is unread.
        if !urgent.isEmpty && isAway && !isLocked {
            wakeDisplay()
            showOverlay(count: urgent.count, titles: urgent.prefix(3).map(\.title))
        } else if urgent.isEmpty {
            hideOverlay()
        }
        if let p = popup, !critical.contains(where: { $0.id == p.identifier?.rawValue }) {
            p.close(); popup = nil
        }
        // Keep making noise: critical every 20s, high every 2 min, until
        // read. One sound per round however many are due (critical, newest first).
        let due = urgent.filter { a in
            let gap: TimeInterval = a.priority == "critical" ? 20 : 120
            return a.date.timeIntervalSinceNow > -24 * 3600 && Date().timeIntervalSince(lastSound[a.id] ?? .distantPast) >= gap
        }
        if let first = due.sorted(by: { ($0.priority == "critical" ? 1 : 0, $0.ts) > ($1.priority == "critical" ? 1 : 0, $1.ts) }).first {
            for a in due { lastSound[a.id] = Date() }
            playSound(first)
        }
    }

    // MARK: presence

    var isAway: Bool {
        let anyInput = CGEventType(rawValue: ~0)!
        return CGEventSource.secondsSinceLastEventType(.combinedSessionState, eventType: anyInput) >= idleSeconds
    }

    var isLocked: Bool {
        guard let d = CGSessionCopyCurrentDictionary() as? [String: Any] else { return false }
        return (d["CGSSessionScreenIsLocked"] as? Bool) ?? false
    }

    /// Wakes a sleeping display / dismisses the screen saver (if not locked).
    private func wakeDisplay() {
        var id: IOPMAssertionID = 0
        IOPMAssertionDeclareUserActivity("tenfour urgent alert" as CFString, kIOPMUserActiveLocal, &id)
    }

    // MARK: outputs

    private func notify(_ a: AlertView, sound: Bool) {
        let c = UNMutableNotificationContent()
        c.title = (a.priority == "critical" ? "🚨 " : "") + a.title
        c.subtitle = "\(a.from.account) · \(a.from.deviceName)"
        c.body = a.message
        c.categoryIdentifier = "alert"
        c.userInfo = ["id": a.id]
        if sound { c.sound = a.isUrgent ? UNNotificationSound(named: UNNotificationSoundName("Sosumi")) : .default }
        c.interruptionLevel = a.isUrgent ? .timeSensitive : .active
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: a.id, content: c, trigger: nil))
    }

    /// A plain notification for things the core noticed (not alerts).
    private func post(id: String, title: String, body: String, urgent: Bool) {
        let c = UNMutableNotificationContent()
        c.title = title
        c.body = body
        c.sound = urgent ? UNNotificationSound(named: UNNotificationSoundName("Sosumi")) : .default
        c.interruptionLevel = urgent ? .timeSensitive : .active
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: c, trigger: nil))
    }

    private func playSound(_ a: AlertView) {
        lastSound[a.id] = Date()
        let name = a.priority == "critical" ? "Sosumi" : a.priority == "high" ? "Sosumi" : "Glass"
        NSSound(named: NSSound.Name(name))?.play()
    }

    private func showOverlay(count: Int, titles: [String]) {
        if !overlays.isEmpty {
            for w in overlays { (w.contentView as? NSHostingView<RedScreen>)?.rootView = RedScreen(count: count, titles: titles, open: openFromOverlay) }
            return
        }
        for screen in NSScreen.screens {
            let w = NSWindow(contentRect: screen.frame, styleMask: .borderless, backing: .buffered, defer: false)
            w.level = .screenSaver + 1
            w.isOpaque = false
            w.backgroundColor = .clear
            w.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]
            w.contentView = NSHostingView(rootView: RedScreen(count: count, titles: titles, open: openFromOverlay))
            w.setFrame(screen.frame, display: true)
            w.orderFrontRegardless()
            overlays.append(w)
        }
    }

    private func hideOverlay() {
        overlays.forEach { $0.orderOut(nil) }
        overlays = []
    }

    /// Clicking the red screen = "read them": mark urgent ones read, open the window.
    private func openFromOverlay() {
        for a in current where a.isUrgent && a.unread { Core.shared.receipt(a.id, "read") }
        hideOverlay()
        openMain()
    }

    private func showPopup(_ a: AlertView) {
        popup?.close()
        let size = NSSize(width: 360, height: 150)
        let vf = NSScreen.main?.visibleFrame ?? .zero
        let p = NSPanel(contentRect: NSRect(x: vf.maxX - size.width - 16, y: vf.maxY - size.height - 16, width: size.width, height: size.height),
                        styleMask: [.nonactivatingPanel, .titled, .fullSizeContentView], backing: .buffered, defer: false)
        p.identifier = NSUserInterfaceItemIdentifier(a.id)
        p.titleVisibility = .hidden
        p.titlebarAppearsTransparent = true
        p.level = .floating
        p.isFloatingPanel = true
        p.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
        p.contentView = NSHostingView(rootView: CriticalPopup(alert: a, read: { [weak self] in
            Core.shared.receipt(a.id, "read"); self?.popup?.close(); self?.popup = nil; self?.openMain()
        }, ack: { [weak self] in
            Core.shared.receipt(a.id, "10-4"); self?.popup?.close(); self?.popup = nil
        }))
        p.orderFrontRegardless()
        popup = p
    }

    // MARK: notification actions

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                            withCompletionHandler done: @escaping () -> Void) {
        let id = response.notification.request.content.userInfo["id"] as? String ?? ""
        let action = response.actionIdentifier
        Task { @MainActor in
            switch action {
            case "ack": Core.shared.receipt(id, "10-4")
            case "read": Core.shared.receipt(id, "read")
            default: Core.shared.receipt(id, "read"); self.openMain()
            }
            done()
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent n: UNNotification,
                                            withCompletionHandler done: @escaping (UNNotificationPresentationOptions) -> Void) {
        done([.banner, .sound, .list])
    }
}

/// Soft red tint over everything, with a count. One click opens and marks read.
struct RedScreen: View {
    var count: Int
    var titles: [String]
    var open: () -> Void

    var body: some View {
        ZStack {
            Color.red.opacity(0.38)
            VStack(spacing: 14) {
                Text(count == 1 ? "1 urgent message" : "\(count) urgent messages")
                    .font(.system(size: 44, weight: .bold))
                ForEach(titles, id: \.self) { Text($0).font(.title2) }
                Text("Click anywhere to read")
                    .font(.headline)
                    .padding(.horizontal, 18).padding(.vertical, 8)
                    .background(.white.opacity(0.2), in: Capsule())
                    .padding(.top, 8)
            }
            .foregroundStyle(.white)
            .shadow(radius: 6)
        }
        .ignoresSafeArea()
        .contentShape(Rectangle())
        .onTapGesture(perform: open)
    }
}

struct CriticalPopup: View {
    var alert: AlertView
    var read: () -> Void
    var ack: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.red)
                Text(alert.title).font(.headline).lineLimit(1)
            }
            Text(alert.message).font(.callout).lineLimit(2).foregroundStyle(.secondary)
            Text("\(alert.from.account) · \(alert.from.deviceName)").font(.caption).foregroundStyle(.secondary)
            Spacer(minLength: 0)
            HStack {
                Spacer()
                Button("Read", action: read)
                Button("10-4", action: ack).keyboardShortcut(.defaultAction)
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}
