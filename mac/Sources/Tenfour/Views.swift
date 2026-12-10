import SwiftUI

enum Tab: String, CaseIterable, Identifiable {
    case alerts = "Alerts", send = "Send", online = "On the network", network = "Network map", people = "People"
    var id: String { rawValue }
    var icon: String {
        switch self {
        case .alerts: "bell"
        case .send: "paperplane"
        case .online: "wifi"
        case .network: "point.3.connected.trianglepath.dotted"
        case .people: "person.2"
        }
    }
}

struct MainView: View {
    @EnvironmentObject var core: Core
    @State private var tab: Tab = .alerts
    @State private var selected: String?
    @Environment(\.openWindow) var openWindow

    var body: some View {
        Group {
            if !core.hasIdentity {
                SetupView()
            } else {
                NavigationSplitView {
                    List(Tab.allCases, selection: $tab) { t in
                        Label(t.rawValue, systemImage: t.icon).tag(t)
                    }
                    .navigationSplitViewColumnWidth(170)
                    .safeAreaInset(edge: .bottom) { StatusFooter().padding(10) }
                } detail: {
                    switch tab {
                    case .alerts: AlertsView(selected: $selected)
                    case .send: SendView(done: { tab = .alerts })
                    case .online: OnlineView()
                    case .network: NetworkView(selected: selected)
                    case .people: PeopleView()
                    }
                }
            }
        }
        .onReceive(NotificationCenter.default.publisher(for: .openTenfourWindow)) { _ in openWindow(id: "main") }
        .onDisappear { NSApp.setActivationPolicy(.accessory) }
    }
}

struct StatusFooter: View {
    @EnvironmentObject var core: Core
    var body: some View {
        HStack(spacing: 6) {
            Circle().fill(core.connected ? .green : .red).frame(width: 8, height: 8)
            VStack(alignment: .leading, spacing: 0) {
                Text(core.connected ? "\(core.state?.linked.count ?? 0) linked" : "core offline").font(.caption)
                if let me = core.state?.me {
                    Text("\(me.accountName) · \(me.deviceName)").font(.caption2).foregroundStyle(.secondary)
                }
            }
            Spacer()
        }
    }
}

// MARK: - Alerts

func priorityColor(_ p: String) -> Color {
    switch p {
    case "critical": .red
    case "high": .orange
    case "low": .blue
    default: .green
    }
}

func levelColor(_ l: String) -> Color {
    switch l {
    case "received": .blue
    case "shown": .purple
    case "read": .green
    case "10-4": .yellow
    case "sender": .white
    default: .gray.opacity(0.5)
    }
}

struct AlertsView: View {
    @EnvironmentObject var core: Core
    @Binding var selected: String?

    enum Row: Identifiable {
        case alert(AlertView), event(EventView)
        var id: String { switch self { case .alert(let a): a.id; case .event(let e): "ev-\(e.kind)-\(e.device)" } }
        var ts: Int64 { switch self { case .alert(let a): a.ts; case .event(let e): e.ts } }
    }

    var rows: [Row] {
        guard let s = core.state else { return [] }
        return (s.alerts.map(Row.alert) + s.events.map(Row.event)).sorted { $0.ts > $1.ts }
    }

    var body: some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 10) {
                if core.state?.alerts.isEmpty ?? true {
                    Text("No alerts yet.").foregroundStyle(.secondary).frame(maxWidth: .infinity).padding(40)
                }
                ForEach(rows) { row in
                    switch row {
                    case .alert(let a): AlertCard(alert: a, selected: selected == a.id)
                        .onTapGesture {
                            selected = a.id
                            if a.unread { core.receipt(a.id, "read") }
                        }
                    case .event(let e):
                        HStack {
                            Text(e.text)
                            Spacer()
                            Text(e.date, style: .relative).monospacedDigit()
                        }
                        .font(.caption).foregroundStyle(.secondary)
                        .padding(.vertical, 4)
                        .overlay(alignment: .top) { Divider() }
                    }
                }
            }
            .padding(20)
        }
        .navigationTitle("Alerts")
    }
}

struct AlertCard: View {
    @EnvironmentObject var core: Core
    var alert: AlertView
    var selected: Bool

    var body: some View {
        HStack(spacing: 0) {
            Rectangle().fill(priorityColor(alert.priority)).frame(width: 4)
            VStack(alignment: .leading, spacing: 6) {
                HStack(alignment: .firstTextBaseline) {
                    Text(alert.priority.uppercased()).font(.caption2.bold())
                        .padding(.horizontal, 6).padding(.vertical, 2)
                        .background(priorityColor(alert.priority).opacity(0.25), in: Capsule())
                    Text(alert.title).font(.headline)
                    if alert.unread { Circle().fill(.blue).frame(width: 7, height: 7) }
                    Spacer()
                    Text(alert.date, format: .relative(presentation: .named)).font(.caption).foregroundStyle(.secondary)
                }
                Text(meta).font(.caption).foregroundStyle(.secondary)
                if !alert.message.isEmpty { Text(alert.message).textSelection(.enabled) }
                FlowReceipts(receipts: alert.receipts)
                if !alert.mine {
                    HStack {
                        Spacer()
                        if alert.myLevel == "10-4" {
                            Label("You sent 10-4", systemImage: "checkmark.circle.fill").font(.caption).foregroundStyle(.secondary)
                        } else {
                            Button("10-4  (got it, on it)") { core.receipt(alert.id, "10-4") }
                                .buttonStyle(.borderedProminent).tint(.yellow).foregroundStyle(.black)
                        }
                    }
                }
            }
            .padding(12)
        }
        .background(.background.secondary, in: RoundedRectangle(cornerRadius: 10))
        .clipShape(RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(selected ? Color.accentColor : .clear, lineWidth: 1.5))
        .contentShape(Rectangle())
    }

    var meta: String {
        var s = alert.mine ? "you" : "\(alert.from.account) · \(alert.from.deviceName)"
        s += alert.to.map { " · to \($0.joined(separator: ", "))" } ?? " · to everyone"
        if alert.strict { s += " · strict" }
        return s
    }
}

struct FlowReceipts: View {
    var receipts: [ReceiptView]
    var body: some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 170), alignment: .leading)], alignment: .leading, spacing: 4) {
            ForEach(receipts, id: \.device) { r in
                HStack(spacing: 5) {
                    Circle().fill(levelColor(r.level)).frame(width: 8, height: 8)
                    Text("\(r.deviceName): \(r.level)").font(.caption)
                }
                .help(r.account)
            }
        }
    }
}

// MARK: - Send

struct SendView: View {
    @EnvironmentObject var core: Core
    var done: () -> Void
    @State private var title = ""
    @State private var message = ""
    @State private var priority = "normal"
    @State private var to = Set<String>()
    @State private var strict = false
    @State private var status = ""

    var body: some View {
        Form {
            TextField("Title", text: $title)
            TextField("Message", text: $message, axis: .vertical).lineLimit(3...8)
            Picker("Priority", selection: $priority) {
                Text("Low — menu bar only").tag("low")
                Text("Normal — notification").tag("normal")
                Text("High — sound, red screen if away").tag("high")
                Text("Critical — keeps going until read").tag("critical")
            }
            Section("Send to (none = everyone)") {
                ForEach(core.state?.accounts ?? []) { a in
                    Toggle(a.name, isOn: Binding(get: { to.contains(a.id) }, set: { on in if on { to.insert(a.id) } else { to.remove(a.id) } }))
                }
                Toggle("Strict: only these accounts' devices may even carry it", isOn: $strict).disabled(to.isEmpty)
            }
            HStack {
                Text(status).foregroundStyle(.secondary)
                Spacer()
                Button("Send alert") {
                    Task {
                        do {
                            try await core.send(title: title, message: message, priority: priority, to: Array(to), strict: strict && !to.isEmpty)
                            title = ""; message = ""; status = "Sent"
                            done()
                        } catch { status = error.localizedDescription }
                    }
                }
                .buttonStyle(.borderedProminent)
                .disabled(title.trimmingCharacters(in: .whitespaces).isEmpty)
                .keyboardShortcut(.return, modifiers: .command)
            }
        }
        .formStyle(.grouped)
        .navigationTitle("Send")
    }
}

// MARK: - People

struct PeopleView: View {
    @EnvironmentObject var core: Core
    @State private var code = ""
    @State private var newAccount = ""
    @State private var error = ""
    // Card prompt: what to do once the codes are typed. Codes live only here.
    @State private var asking: [Int] = []
    @State private var typed: [String] = []
    @State private var onCodes: (([CardCodeInput]) async throws -> Void)?
    @State private var newCodes: [String] = []

    var hasCard: Bool { core.state?.me.card == true }
    var free: [Int] { core.state?.me.cardFree ?? [] }

    var body: some View {
        Form {
            Section("Code card") {
                if hasCard {
                    LabeledContent("Codes left", value: "\(free.count) of 12")
                    Text("Each invite or removal asks for one code from your card, and that code is then used up.")
                        .font(.caption).foregroundStyle(.secondary)
                    Button("Make a new card (needs 3 codes)") {
                        withCodes(3) { old in newCodes = try await core.newCard(old: old) }
                    }
                    .disabled(free.count < 3)
                } else {
                    Text("Not set up. Right now any member device can invite its own devices, and a stolen device could too. A code card is 12 one-time codes that you keep on paper. After you make it, every invite and removal needs one code, and the codes are stored on no device. Current devices stay members.")
                        .font(.caption).foregroundStyle(.secondary)
                    Button("Make code card") {
                        Task {
                            do { newCodes = try await core.newCard(); error = "" }
                            catch { self.error = error.localizedDescription }
                        }
                    }
                }
            }
            ForEach(core.state?.accounts ?? []) { a in
                Section {
                    ForEach(a.devices.compactMap { $0 }) { d in
                        HStack {
                            Circle().fill(d.revoked ? .gray : d.online ? .green : .red).frame(width: 8, height: 8)
                            Text(d.name + (d.me ? " (this Mac)" : ""))
                            Spacer()
                            Text(d.revoked ? "removed" : d.online ? "online" : lastSeen(d)).foregroundStyle(.secondary).font(.caption)
                            if !d.me && !d.revoked && (hasCard || a.id == core.state?.me.account || core.state?.me.admin == true) {
                                Button("Remove", role: .destructive) {
                                    withCodes(hasCard ? 1 : 0) { c in try await core.revoke(d.id, code: c.first) }
                                }
                            }
                        }
                    }
                } header: {
                    HStack { Text(a.name); Text(a.role).foregroundStyle(.secondary) }
                }
            }
            Section("Add a device or person") {
                Text("Make a code, then on the new device: tenfour join <code> --device NAME. It only has to reach one device; the rest learn about it as they sync.")
                    .font(.caption).foregroundStyle(.secondary)
                HStack {
                    Button("Invite another device of mine") {
                        withCodes(hasCard ? 1 : 0) { c in code = try await core.invite(kind: "device", code: c.first) }
                    }
                    if hasCard || core.state?.me.admin == true {
                        TextField("New account name", text: $newAccount).frame(maxWidth: 200)
                        Button("Invite account") {
                            withCodes(hasCard ? 1 : 0) { c in code = try await core.invite(kind: "account", accountName: newAccount, code: c.first) }
                        }
                        .disabled(newAccount.isEmpty)
                    }
                }
                if !code.isEmpty {
                    HStack {
                        Text(code).font(.system(.caption, design: .monospaced)).textSelection(.enabled).lineLimit(3)
                        Button("Copy") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(code, forType: .string) }
                    }
                }
                if !error.isEmpty { Text(error).foregroundStyle(.red) }
            }
        }
        .formStyle(.grouped)
        .navigationTitle("People")
        .sheet(isPresented: Binding(get: { !asking.isEmpty }, set: { if !$0 { asking = [] } })) { codePrompt }
        .sheet(isPresented: Binding(get: { !newCodes.isEmpty }, set: { if !$0 { newCodes = [] } })) {
            CardSheet(codes: newCodes) { newCodes = [] }
        }
    }

    /// Asks for `count` random unused card codes, then runs `action` with them.
    func withCodes(_ count: Int, _ action: @escaping ([CardCodeInput]) async throws -> Void) {
        error = ""
        if count == 0 {
            Task {
                do { try await action([]) } catch { self.error = error.localizedDescription }
            }
            return
        }
        asking = Array(free.shuffled().prefix(count)).sorted()
        typed = Array(repeating: "", count: asking.count)
        onCodes = action
    }

    var codePrompt: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(asking.count == 1 ? "Enter a code from your card" : "Enter \(asking.count) codes from your card").font(.headline)
            ForEach(asking.indices, id: \.self) { i in
                HStack {
                    Text("Code #\(asking[i])").frame(width: 70, alignment: .leading)
                    SecureField("XXXXX-XXXXX", text: $typed[i]).frame(width: 180)
                }
            }
            Text("Each code works once.").font(.caption).foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Cancel") { asking = [] }.keyboardShortcut(.cancelAction)
                Button("Continue") {
                    let codes = zip(asking, typed).map { CardCodeInput(n: $0, code: $1) }
                    let action = onCodes
                    asking = []; typed = []
                    Task {
                        do { try await action?(codes) } catch { self.error = error.localizedDescription }
                    }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(typed.contains { $0.filter(\.isLetter).count + $0.filter(\.isNumber).count < 10 })
            }
        }
        .padding(20)
    }

    func lastSeen(_ d: NodeView) -> String {
        guard let t = d.lastSeen else { return "never seen" }
        return "seen " + Date(timeIntervalSince1970: Double(t) / 1000).formatted(.relative(presentation: .named))
    }
}

/// Shows a new code card once, with Print. Nothing keeps the codes after this closes.
struct CardSheet: View {
    var codes: [String]
    var done: () -> Void
    @State private var confirmed = false

    var card: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("tenfour code card").font(.title2.bold())
            Text("Keep this somewhere safe. Each code works once. Made \(Date().formatted(date: .abbreviated, time: .omitted)).")
                .font(.caption).foregroundStyle(.secondary)
            Grid(alignment: .leading, horizontalSpacing: 28, verticalSpacing: 8) {
                ForEach(0..<6, id: \.self) { r in
                    GridRow {
                        ForEach([r, r + 6], id: \.self) { i in
                            HStack(spacing: 10) {
                                Text("\(i + 1)").foregroundStyle(.secondary).frame(width: 22, alignment: .trailing)
                                Text(codes[i]).font(.system(.title3, design: .monospaced))
                            }
                        }
                    }
                }
            }
        }
        .padding(24)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            card.textSelection(.enabled)
            Text("These codes are stored nowhere. Print or write them down before closing. Lose the card and nobody can be added or removed again.")
                .font(.callout).foregroundStyle(.red)
            Toggle("I've saved the codes", isOn: $confirmed)
            HStack {
                Button("Print") { printCard() }
                Spacer()
                Button("Done") { done() }.keyboardShortcut(.defaultAction).disabled(!confirmed)
            }
        }
        .padding(20)
        .frame(width: 560)
        .interactiveDismissDisabled(!confirmed)
    }

    @MainActor func printCard() {
        let view = NSHostingView(rootView: card.environment(\.colorScheme, .light).background(Color.white))
        view.frame = NSRect(x: 0, y: 0, width: 540, height: 320)
        let info = NSPrintInfo.shared.copy() as! NSPrintInfo
        info.horizontalPagination = .fit
        info.verticalPagination = .fit
        NSPrintOperation(view: view, printInfo: info).run()
    }
}

// MARK: - Settings

struct SettingsView: View {
    @AppStorage("idleSeconds") var idleSeconds: Double = 120
    var body: some View {
        Form {
            Picker("Count me as away after", selection: $idleSeconds) {
                Text("1 minute").tag(60.0)
                Text("2 minutes").tag(120.0)
                Text("5 minutes").tag(300.0)
                Text("10 minutes").tag(600.0)
            }
            Text("When you're away, unread high and critical alerts turn the screen red. If the Mac is locked, you get sound and a notification instead.")
                .font(.caption).foregroundStyle(.secondary)
        }
        .formStyle(.grouped)
        .frame(width: 420)
        .padding()
    }
}

// MARK: - Setup

struct SetupView: View {
    @EnvironmentObject var core: Core
    @State private var mode = 0
    @State private var account = NSFullUserName().components(separatedBy: " ").first?.lowercased() ?? "me"
    @State private var device = Host.current().localizedName ?? "mac"
    @State private var code = ""
    @State private var error = ""

    var body: some View {
        VStack(spacing: 18) {
            Text("10-4").font(.system(size: 48, weight: .black)).foregroundStyle(.yellow)
            Text("Set up tenfour on this Mac").font(.title2)
            Picker("", selection: $mode) {
                Text("Join an existing network").tag(0)
                Text("Start a new network").tag(1)
            }.pickerStyle(.segmented).frame(width: 380)
            Form {
                TextField("This device's name", text: $device)
                if mode == 0 {
                    TextField("Invite code", text: $code, axis: .vertical).lineLimit(2...4)
                    TextField("Account name (only for a new-account invite)", text: $account)
                } else {
                    TextField("Your account name", text: $account)
                }
            }.formStyle(.grouped).frame(width: 480)
            if !error.isEmpty { Text(error).foregroundStyle(.red).frame(width: 460) }
            Button(mode == 0 ? "Join" : "Create network") {
                error = (mode == 0 ? core.join(code: code, device: device, account: account)
                                   : core.createNetwork(account: account, device: device)) ?? ""
            }
            .buttonStyle(.borderedProminent)
            .disabled(device.isEmpty || (mode == 0 ? code.isEmpty : account.isEmpty))
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
