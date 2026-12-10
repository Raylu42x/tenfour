import SwiftUI

/// Live map of devices and links. With an alert selected (click one in
/// Alerts), each device is colored by how far that alert got on it.
struct NetworkView: View {
    @EnvironmentObject var core: Core
    var selected: String?
    @State private var pos: [String: CGPoint] = [:]

    var body: some View {
        let s = core.state
        let alert = s?.alerts.first { $0.id == selected }
        let nodes = (s?.graph.nodes ?? []).filter { !$0.revoked }
        let links = (s?.graph.links ?? []).filter { l in nodes.contains { $0.id == l.a } && nodes.contains { $0.id == l.b } }
        let accounts = Array(Set(nodes.map(\.account))).sorted()

        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 14) {
                Text(alert.map { "Showing: \"\($0.title)\"" } ?? "Select an alert in Alerts to see who has it")
                    .font(.callout).foregroundStyle(.secondary)
                Spacer()
                ForEach(["none", "received", "shown", "read", "10-4"], id: \.self) { l in
                    HStack(spacing: 4) { Circle().fill(levelColor(l)).frame(width: 8, height: 8); Text(l).font(.caption) }
                }
                Text("— solid: same network · dotted: Tailscale · dashed: internet").font(.caption).foregroundStyle(.secondary)
            }
            GeometryReader { geo in
                Canvas { ctx, size in
                    let p = layout(nodes: nodes, links: links, size: size)
                    for l in links {
                        guard let a = p[l.a], let b = p[l.b] else { continue }
                        var path = Path(); path.move(to: a); path.addLine(to: b)
                        let dash: [CGFloat] = l.via == "lan" ? [] : l.via == "tailnet" ? [2, 4] : [7, 5]
                        ctx.stroke(path, with: .color(.gray.opacity(0.7)), style: StrokeStyle(lineWidth: 2, dash: dash))
                    }
                    for n in nodes {
                        guard let c = p[n.id] else { continue }
                        let acctColor = palette[(accounts.firstIndex(of: n.account) ?? 0) % palette.count]
                        let level = alert.map { a in a.from.device == n.id ? "sender" : a.receipts.first { $0.device == n.id }?.level ?? "none" }
                        let r: CGFloat = n.me ? 16 : 13
                        let rect = CGRect(x: c.x - r, y: c.y - r, width: r * 2, height: r * 2)
                        ctx.opacity = n.online ? 1 : 0.4
                        ctx.fill(Path(ellipseIn: rect), with: .color(level.map(levelColor) ?? acctColor))
                        ctx.stroke(Path(ellipseIn: rect), with: .color(acctColor), lineWidth: 3)
                        ctx.draw(Text(n.name + (n.me ? " (me)" : "")).font(.caption).bold(), at: CGPoint(x: c.x, y: c.y + r + 10))
                        ctx.draw(Text(n.account + (level.map { " · \($0)" } ?? "") + (n.online ? "" : " · offline"))
                                    .font(.caption2).foregroundColor(.secondary), at: CGPoint(x: c.x, y: c.y + r + 24))
                        ctx.opacity = 1
                    }
                }
                .background(.background.secondary, in: RoundedRectangle(cornerRadius: 10))
                .onChange(of: geo.size) { pos = [:] }
            }
        }
        .padding(20)
        .navigationTitle("Network")
    }

    let palette: [Color] = [.blue, .green, .orange, .purple, .pink, .teal]

    /// Small force-directed layout; seeded by id so it's stable between redraws.
    func layout(nodes: [NodeView], links: [LinkView], size: CGSize) -> [String: CGPoint] {
        var p: [String: CGPoint] = [:]
        let w = size.width, h = size.height
        for (i, n) in nodes.enumerated() {
            let angle = Double(i) / Double(max(nodes.count, 1)) * 2 * .pi
            p[n.id] = CGPoint(x: w / 2 + cos(angle) * min(w, h) * 0.3, y: h / 2 + sin(angle) * min(w, h) * 0.3)
        }
        for _ in 0..<200 {
            for a in nodes {
                for b in nodes where a.id != b.id {
                    guard var pa = p[a.id], let pb = p[b.id] else { continue }
                    let dx = pa.x - pb.x, dy = pa.y - pb.y
                    let d2 = max(dx * dx + dy * dy, 100)
                    let f = (a.account == b.account ? 4000 : 9000) / d2
                    pa.x += dx * f / 20; pa.y += dy * f / 20
                    p[a.id] = pa
                }
            }
            for l in links {
                guard var pa = p[l.a], var pb = p[l.b] else { continue }
                let dx = pb.x - pa.x, dy = pb.y - pa.y
                pa.x += dx * 0.02; pa.y += dy * 0.02; pb.x -= dx * 0.02; pb.y -= dy * 0.02
                p[l.a] = pa; p[l.b] = pb
            }
            for n in nodes {
                guard var q = p[n.id] else { continue }
                q.x += (w / 2 - q.x) * 0.01; q.y += (h / 2 - q.y) * 0.01
                q.x = min(w - 70, max(70, q.x)); q.y = min(h - 50, max(40, q.y))
                p[n.id] = q
            }
        }
        return p
    }
}
