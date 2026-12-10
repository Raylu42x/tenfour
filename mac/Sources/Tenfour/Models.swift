import Foundation

// Mirrors core/internal/mesh/view.go (GET /api/state).

struct MeView: Codable {
    var device: String
    var deviceName: String
    var account: String
    var accountName: String
    var member: Bool
    var admin: Bool
    var card: Bool?
    var cardFree: [Int]?
}

struct NodeView: Codable, Identifiable, Hashable {
    var id: String
    var name: String
    var account: String
    var revoked: Bool
    var me: Bool
    var lastSeen: Int64?
    var online: Bool
    var direct: String?
    var route: [String]?
    var platform: String?
    var version: String?
    var clockOffset: Int64?   // its clock minus ours, ms
    var down: Bool?           // the watchdog reported it offline
}

/// Something this device's core noticed: nobody read an urgent alert, a
/// device went offline or came back, clocks disagree, an alert flood.
struct NoticeView: Codable, Identifiable, Hashable {
    var id: String
    var kind: String
    var ts: Int64
    var priority: String
    var title: String
    var message: String
    var alert: String?
    var device: String?
    var date: Date { Date(timeIntervalSince1970: Double(ts) / 1000) }
}

struct AccountView: Codable, Identifiable {
    var id: String
    var name: String
    var role: String
    var devices: [NodeView?]
}

struct FromView: Codable, Hashable {
    var device: String
    var deviceName: String
    var account: String
}

struct ReceiptView: Codable, Hashable {
    var device: String
    var deviceName: String
    var account: String
    var level: String
}

struct AlertView: Codable, Identifiable, Hashable {
    var id: String
    var ts: Int64
    var expires: Int64
    var mine: Bool
    var from: FromView
    var title: String
    var message: String
    var priority: String
    var to: [String]?
    var strict: Bool
    var myLevel: String
    var receipts: [ReceiptView]

    var date: Date { Date(timeIntervalSince1970: Double(ts) / 1000) }
    var isUrgent: Bool { priority == "high" || priority == "critical" }
    /// Not yet read by a person on this device.
    var unread: Bool { !mine && ["none", "received", "shown"].contains(myLevel) }
    var expired: Bool { expires > 0 && Date().timeIntervalSince1970 * 1000 > Double(expires) }
}

struct LinkView: Codable, Hashable {
    var a: String
    var b: String
    var via: String
}

struct GraphView: Codable {
    var nodes: [NodeView]
    var links: [LinkView]
}

struct EventView: Codable, Hashable {
    var kind: String
    var ts: Int64
    var device: String
    var deviceName: String
    var account: String
    var by: String?

    var date: Date { Date(timeIntervalSince1970: Double(ts) / 1000) }
    var text: String {
        switch kind {
        case "created": return "\(account) started this network (\(deviceName))"
        case "account-joined": return "\(account) joined (\(deviceName)) — alerts below were never sent to them"
        case "device-added": return "\(account) added \(deviceName) — it didn't get alerts below"
        case "device-removed": return "\(account)'s \(deviceName) was removed by \(by ?? "?")"
        default: return kind
        }
    }
}

struct StateView: Codable {
    var events: [EventView]
    var me: MeView
    var accounts: [AccountView]
    var alerts: [AlertView]
    var graph: GraphView
    var linked: [String]
    var ringer: String
    var notices: [NoticeView]?
}

let levelOrder = ["none", "received", "shown", "read", "10-4"]
