import SwiftUI

/// "Who is on the network": every device, whether it's reachable right now,
/// and how — directly (same Wi-Fi / Tailscale / internet) or through others.
struct OnlineView: View {
    @EnvironmentObject var core: Core

    var devices: [NodeView] {
        (core.state?.graph.nodes ?? []).filter { !$0.revoked }.sorted {
            if $0.me != $1.me { return $0.me }
            if $0.online != $1.online { return $0.online }
            return $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
        }
    }

    var body: some View {
        let list = devices
        let up = list.filter(\.online).count
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                HStack(spacing: 24) {
                    Stat(value: "\(up)", label: "online", color: .green)
                    Stat(value: "\(list.count - up)", label: "offline", color: list.count - up > 0 ? .red : .secondary)
                    Stat(value: "\(core.state?.linked.count ?? 0)", label: "linked directly", color: .blue)
                    Stat(value: "\(core.state?.accounts.count ?? 0)", label: "accounts", color: .secondary)
                }
                VStack(spacing: 0) {
                    ForEach(list) { d in
                        DeviceRow(device: d)
                        if d.id != list.last?.id { Divider() }
                    }
                }
                .background(.background.secondary, in: RoundedRectangle(cornerRadius: 10))
                Text("Online means reachable right now, directly or through other devices. Alerts also reach offline devices later, when they reconnect.")
                    .font(.caption).foregroundStyle(.secondary)
                let notices = core.state?.notices ?? []
                if !notices.isEmpty {
                    Text("Noticed by this Mac").font(.headline).padding(.top, 8)
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(notices.prefix(20)) { nt in
                            HStack(alignment: .firstTextBaseline, spacing: 10) {
                                Image(systemName: noticeIcon(nt.kind)).foregroundStyle(nt.priority == "high" ? .orange : .secondary)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(nt.title).font(.callout.weight(.medium))
                                    Text(nt.message).font(.caption).foregroundStyle(.secondary)
                                }
                                Spacer()
                                Text(nt.date.formatted(.relative(presentation: .named))).font(.caption).foregroundStyle(.secondary)
                            }
                            .padding(.horizontal, 14).padding(.vertical, 8)
                            if nt.id != notices.prefix(20).last?.id { Divider() }
                        }
                    }
                    .background(.background.secondary, in: RoundedRectangle(cornerRadius: 10))
                }
            }
            .padding(20)
        }
        .navigationTitle("On the network")
    }
}

private func noticeIcon(_ kind: String) -> String {
    switch kind {
    case "down": return "exclamationmark.triangle"
    case "back": return "checkmark.circle"
    case "isolated": return "wifi.slash"
    case "clock": return "clock.badge.exclamationmark"
    case "unread": return "bell.badge"
    case "flood": return "water.waves"
    default: return "info.circle"
    }
}

private struct Stat: View {
    var value: String
    var label: String
    var color: Color
    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(value).font(.system(size: 28, weight: .semibold)).foregroundStyle(color)
            Text(label).font(.caption).foregroundStyle(.secondary)
        }
    }
}

private struct DeviceRow: View {
    var device: NodeView

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: icon)
                .font(.title3)
                .frame(width: 28)
                .foregroundStyle(device.online ? .primary : .secondary)
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(device.name + (device.me ? " (this Mac)" : "")).font(.headline)
                    Text(device.account).font(.caption)
                        .padding(.horizontal, 6).padding(.vertical, 1)
                        .background(.quaternary, in: Capsule())
                }
                Text(platformText).font(.caption).foregroundStyle(.secondary)
                if let c = clockText {
                    Label(c, systemImage: "clock.badge.exclamationmark").font(.caption).foregroundStyle(.orange)
                }
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 2) {
                HStack(spacing: 6) {
                    Circle().fill(device.online ? Color.green : Color.red).frame(width: 8, height: 8)
                    Text(connection).font(.callout)
                }
                Text(seen).font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(.horizontal, 14).padding(.vertical, 10)
        .opacity(device.online ? 1 : 0.7)
    }

    /// Only worth showing when it's off by 30 s or more.
    var clockText: String? {
        guard let off = device.clockOffset, abs(off) >= 30_000 else { return nil }
        let s = abs(off) / 1000
        let amount = s < 120 ? "\(s) s" : s < 7200 ? "\(s / 60) min" : "\(s / 3600) h"
        return "clock \(amount) \(off > 0 ? "ahead of" : "behind") this Mac"
    }

    var connection: String {
        if device.me { return "this device" }
        if device.down == true && !device.online { return "offline (reported)" }
        switch device.direct {
        case "lan": return "direct · same network"
        case "tailnet": return "direct · Tailscale"
        case "wan": return "direct · internet"
        default: break
        }
        if let r = device.route, !r.isEmpty { return "via " + r.joined(separator: " → ") }
        return "offline"
    }

    var seen: String {
        if device.me || (device.online && device.direct != nil) { return "now" }
        guard let t = device.lastSeen else { return "never seen" }
        return "last heard " + Date(timeIntervalSince1970: Double(t) / 1000).formatted(.relative(presentation: .named))
    }

    var platformText: String {
        let os = device.platform.map { p -> String in
            let parts = p.split(separator: "/")
            let name = ["darwin": "macOS", "linux": "Linux", "windows": "Windows"][String(parts.first ?? "")] ?? String(parts.first ?? "")
            return parts.count > 1 ? "\(name) \(parts[1])" : name
        } ?? "unknown system"
        return os + (device.version.map { $0.isEmpty ? "" : " · tenfour \($0)" } ?? "")
    }

    var icon: String {
        guard let p = device.platform else { return "questionmark.circle" }
        if p.hasPrefix("darwin") { return "laptopcomputer" }
        if p.hasPrefix("linux/arm") { return "cpu" }
        if p.hasPrefix("linux") { return "server.rack" }
        if p.hasPrefix("windows") { return "pc" }
        return "desktopcomputer"
    }
}
