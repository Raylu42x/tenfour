import AppKit
import ServiceManagement
import SwiftUI

@main
struct TenfourApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var delegate
    @StateObject private var core = Core.shared

    var body: some Scene {
        Window("tenfour", id: "main") {
            MainView()
                .environmentObject(core)
                .frame(minWidth: 760, minHeight: 520)
        }
        .defaultSize(width: 920, height: 640)

        MenuBarExtra {
            MenuContent().environmentObject(core)
        } label: {
            MenuIcon().environmentObject(core)
        }

        Settings {
            SettingsView().environmentObject(core)
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ n: Notification) {
        // Menu-bar app: no Dock icon unless a window is open.
        NSApp.setActivationPolicy(.accessory)
        try? SMAppService.mainApp.register() // start at login
        Task { @MainActor in
            Alarm.shared.openMain = { openMainWindow() }
            Alarm.shared.setup()
            Core.shared.onState = { Alarm.shared.update($0) }
            Core.shared.start()
            if !Core.shared.hasIdentity { openMainWindow() }
        }
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    /// Opening the app again (Finder, Spotlight, Dock) shows the window.
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows: Bool) -> Bool {
        Task { @MainActor in openMainWindow() }
        return true
    }
}

@MainActor
func openMainWindow() {
    NSApp.setActivationPolicy(.regular)
    NSApp.activate(ignoringOtherApps: true)
    if let w = NSApp.windows.first(where: { $0.identifier?.rawValue.hasPrefix("main") == true || $0.title == "tenfour" }) {
        w.makeKeyAndOrderFront(nil)
    } else {
        // SwiftUI creates the window on demand via the openWindow action.
        NotificationCenter.default.post(name: .openTenfourWindow, object: nil)
    }
}

extension Notification.Name {
    static let openTenfourWindow = Notification.Name("openTenfourWindow")
}

struct MenuIcon: View {
    @EnvironmentObject var core: Core
    var body: some View {
        let unread = core.state?.alerts.filter { $0.unread && !$0.expired }.count ?? 0
        let urgent = core.state?.alerts.contains { $0.unread && $0.isUrgent && !$0.expired } ?? false
        HStack(spacing: 2) {
            Image(systemName: !core.connected ? "antenna.radiowaves.left.and.right.slash"
                  : urgent ? "exclamationmark.triangle.fill" : "antenna.radiowaves.left.and.right")
            if unread > 0 { Text("\(unread)") }
        }
    }
}

struct MenuContent: View {
    @EnvironmentObject var core: Core
    @Environment(\.openWindow) var openWindow

    var body: some View {
        let s = core.state
        Text(core.connected ? "Linked to \(s?.linked.count ?? 0) device(s)" : "Core not running")
        if let s {
            Text("\(s.me.accountName) · \(s.me.deviceName)")
            Divider()
            let unread = s.alerts.filter { $0.unread && !$0.expired }
            if unread.isEmpty { Text("No unread alerts") }
            ForEach(unread.prefix(6)) { a in
                Button("\(a.priority == "critical" ? "🚨 " : a.isUrgent ? "⚠️ " : "")\(a.title) — \(a.from.account)") {
                    core.receipt(a.id, "read")
                    show()
                }
            }
        }
        Divider()
        Button("Open tenfour") { show() }.keyboardShortcut("o")
        SettingsLink { Text("Settings…") }
        Button("Quit tenfour app") { NSApp.terminate(nil) }.keyboardShortcut("q")
            .help("The core keeps relaying in the background and will ring by itself.")
    }

    func show() {
        openWindow(id: "main")
        openMainWindow()
    }
}
