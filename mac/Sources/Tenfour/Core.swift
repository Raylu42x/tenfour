import Foundation

/// Talks to the tenfour core over its local API and keeps it running.
@MainActor
final class Core: ObservableObject {
    static let shared = Core()

    @Published var state: StateView?
    @Published var connected = false
    @Published var hasIdentity = false
    @Published var lastError: String?

    let dataDir = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".tenfour")
    var onState: ((StateView) -> Void)?

    private var webPort = 47480
    private var deviceID = ""
    private var streamTask: Task<Void, Never>?

    /// The core binary shipped inside Tenfour.app.
    var bundledBinary: URL? {
        Bundle.main.resourceURL.map { $0.appendingPathComponent("tenfour") }
            .flatMap { FileManager.default.isExecutableFile(atPath: $0.path) ? $0 : nil }
    }

    func start() {
        readLocalFiles()
        guard hasIdentity else { return }
        ensureCoreAgent()
        streamTask?.cancel()
        streamTask = Task { await self.streamLoop() }
    }

    func readLocalFiles() {
        struct Ident: Decodable { var deviceId: String }
        struct Cfg: Decodable { var webPort: Int? }
        if let d = try? Data(contentsOf: dataDir.appendingPathComponent("identity.json")),
           let id = try? JSONDecoder().decode(Ident.self, from: d) {
            deviceID = id.deviceId
            hasIdentity = true
        } else {
            hasIdentity = false
        }
        if let d = try? Data(contentsOf: dataDir.appendingPathComponent("config.json")),
           let c = try? JSONDecoder().decode(Cfg.self, from: d), let p = c.webPort, p > 0 {
            webPort = p
        }
    }

    // MARK: API

    private func request(_ path: String, body: [String: Any]? = nil) -> URLRequest {
        var r = URLRequest(url: URL(string: "http://127.0.0.1:\(webPort)\(path)")!)
        r.timeoutInterval = 5
        r.setValue("app", forHTTPHeaderField: "X-Tenfour-Client")
        if let body {
            r.httpMethod = "POST"
            r.setValue("1", forHTTPHeaderField: "X-Tenfour")
            r.setValue("application/json", forHTTPHeaderField: "Content-Type")
            r.httpBody = try? JSONSerialization.data(withJSONObject: body)
        }
        return r
    }

    @discardableResult
    func post(_ path: String, _ body: [String: Any]) async throws -> [String: Any] {
        let (data, resp) = try await URLSession.shared.data(for: request(path, body: body))
        let obj = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] ?? [:]
        if (resp as? HTTPURLResponse)?.statusCode != 200 {
            throw NSError(domain: "tenfour", code: 1, userInfo: [NSLocalizedDescriptionKey: obj["error"] as? String ?? "request failed"])
        }
        await refresh()
        return obj
    }

    func refresh() async {
        do {
            let (data, resp) = try await URLSession.shared.data(for: request("/api/state"))
            guard let http = resp as? HTTPURLResponse, http.statusCode == 200,
                  http.value(forHTTPHeaderField: "X-Tenfour-Device") == deviceID else {
                connected = false
                return
            }
            let s = try JSONDecoder().decode(StateView.self, from: data)
            state = s
            connected = true
            onState?(s)
        } catch {
            connected = false
        }
    }

    /// Server-sent events: refresh whenever the core says something changed.
    /// The open stream is also how the core knows the app is alive.
    private func streamLoop() async {
        while !Task.isCancelled {
            await refresh()
            var req = request("/api/events")
            req.timeoutInterval = 3600
            do {
                let (bytes, _) = try await URLSession.shared.bytes(for: req)
                for try await line in bytes.lines where line.hasPrefix("data:") {
                    await refresh()
                }
            } catch {}
            connected = false
            try? await Task.sleep(for: .seconds(2))
        }
    }

    // MARK: actions

    func receipt(_ id: String, _ level: String) {
        Task { try? await post("/api/receipt", ["id": id, "level": level]) }
    }

    func send(title: String, message: String, priority: String, to: [String], strict: Bool) async throws {
        try await post("/api/send", ["title": title, "message": message, "priority": priority, "to": to, "strict": strict])
    }

    func invite(kind: String, accountName: String = "", admin: Bool = false, code: CardCodeInput? = nil) async throws -> String {
        var body: [String: Any] = ["kind": kind, "accountName": accountName, "role": admin ? "admin" : "member"]
        if let code { body["code"] = code.json }
        let r = try await post("/api/invite", body)
        return r["code"] as? String ?? ""
    }

    func revoke(_ device: String, code: CardCodeInput? = nil) async throws {
        var body: [String: Any] = ["device": device]
        if let code { body["code"] = code.json }
        try await post("/api/revoke", body)
    }

    /// Makes a code card. The returned codes exist nowhere else.
    func newCard(old: [CardCodeInput] = []) async throws -> [String] {
        let r = try await post("/api/card", ["old": old.map(\.json)])
        return r["codes"] as? [String] ?? []
    }

    // MARK: setup

    /// Runs the bundled CLI (init / join). Returns combined output.
    func runCLI(_ args: [String]) -> (ok: Bool, output: String) {
        guard let bin = bundledBinary else { return (false, "core binary missing from app bundle") }
        let p = Process()
        p.executableURL = bin
        p.arguments = args + ["--data", dataDir.path]
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = pipe
        do { try p.run() } catch { return (false, error.localizedDescription) }
        p.waitUntilExit()
        let out = String(data: pipe.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
        return (p.terminationStatus == 0, out)
    }

    func createNetwork(account: String, device: String) -> String? {
        let r = runCLI(["init", "--account", account, "--device", device])
        if !r.ok { return r.output }
        _ = runCLI(["ringer", "app"])
        start()
        return nil
    }

    func join(code: String, device: String, account: String) -> String? {
        var args = ["join", code, "--device", device]
        if !account.isEmpty { args += ["--account", account] }
        let r = runCLI(args)
        if !r.ok { return r.output }
        _ = runCLI(["ringer", "app"])
        start()
        return nil
    }

    /// Keeps the core running under launchd (independent of this app), using
    /// the binary inside the app bundle, with the app doing the alarming.
    func ensureCoreAgent() {
        guard let bin = bundledBinary else { return }
        let agents = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/LaunchAgents")
        let plistURL = agents.appendingPathComponent("com.tenfour.node.plist")
        let log = dataDir.appendingPathComponent("tenfour.log").path
        let plist: [String: Any] = [
            "Label": "com.tenfour.node",
            "ProgramArguments": [bin.path, "run", "--ringer", "app", "--data", dataDir.path],
            "RunAtLoad": true,
            "KeepAlive": true,
            "ThrottleInterval": 10,
            "StandardOutPath": log,
            "StandardErrorPath": log,
        ]
        let existing = (try? Data(contentsOf: plistURL)).flatMap {
            try? PropertyListSerialization.propertyList(from: $0, format: nil) as? [String: Any]
        }
        let wanted = plist["ProgramArguments"] as! [String]
        if (existing?["ProgramArguments"] as? [String]) == wanted { return }

        try? FileManager.default.createDirectory(at: agents, withIntermediateDirectories: true)
        guard let data = try? PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0) else { return }
        let uid = getuid()
        launchctl(["bootout", "gui/\(uid)/com.tenfour.node"])
        try? data.write(to: plistURL)
        launchctl(["bootstrap", "gui/\(uid)", plistURL.path])
    }

    @discardableResult
    private func launchctl(_ args: [String]) -> Int32 {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        p.arguments = args
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        try? p.run()
        p.waitUntilExit()
        return p.terminationStatus
    }
}

struct CardCodeInput {
    var n: Int
    var code: String
    var json: [String: Any] { ["n": n, "code": code] }
}
