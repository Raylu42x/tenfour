// swift-tools-version: 5.10
import PackageDescription

let package = Package(
    name: "Tenfour",
    platforms: [.macOS(.v14)],
    targets: [
        .executableTarget(
            name: "Tenfour",
            path: "Sources/Tenfour",
            swiftSettings: [.unsafeFlags(["-parse-as-library"])]
        )
    ]
)
