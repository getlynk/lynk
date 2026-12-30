// SimulatorKit selectors adapted from serve-sim. See NOTICE.md.
import Foundation
import IOSurface

func micros() -> UInt64 { DispatchTime.now().uptimeNanoseconds / 1000 }

enum EngineError: Error {
    case device, display, hid, buffer, encoder, message
}

@objc private protocol Framebuffer {
    @objc(registerScreenCallbacksWithUUID:callbackQueue:frameCallback:surfacesChangedCallback:propertiesChangedCallback:)
    func listen(_ id: UUID, _ queue: DispatchQueue, _ frame: @escaping @convention(block) () -> Void,
                _ surfaces: @escaping @convention(block) (IOSurface?, IOSurface?) -> Void,
                _ properties: @escaping @convention(block) (AnyObject?) -> Void)
    @objc(screenID) func panelID() -> UInt32
    @objc(screenType) func panelType() -> UInt64
    @objc(uiOrientation) func orientation() -> UInt64
}

private extension NSObject {
    func get(_ name: String) -> NSObject? {
        let selector = NSSelectorFromString(name)
        guard responds(to: selector) else { return nil }
        return perform(selector)?.takeUnretainedValue() as? NSObject
    }
}

// Where a finger on the upright picture lands: which panel, and how many
// quarter turns clockwise bring that panel's picture upright.
struct Place {
    var screen: UInt32
    var turns = 0

    func panel(_ x: Double, _ y: Double) -> (Double, Double) {
        [(x, y), (y, 1 - x), (1 - x, 1 - y), (1 - y, x)][turns]
    }
}

// A foldable has a panel for each side. The one not in use is black.
final class Display {
    private struct Panel {
        let screen: UInt32
        let descriptor: NSObject
        var surface: IOSurface?

        var dark: Bool {
            guard let s = surface, s.bytesPerElement == 4, s.lock(options: .readOnly, seed: nil) == 0 else { return true }
            defer { s.unlock(options: .readOnly, seed: nil) }
            let pixels = s.baseAddress.assumingMemoryBound(to: UInt32.self)
            for y in stride(from: 8, to: s.height, by: 32) {
                for x in stride(from: 8, to: s.width, by: 32) where pixels[y * s.bytesPerRow / 4 + x] & 0xffffff != 0 { return false }
            }
            return true
        }
    }

    let device: NSObject
    let queue = DispatchQueue(label: "display", qos: .userInteractive)
    private let io: NSObject
    private var panels = [Panel](), lit = 0
    private let lock = NSLock()
    private var at: Place
    var place: Place { lock.withLock { at } }

    init(_ udid: UUID) throws {
        let dev = ProcessInfo.processInfo.environment["DEVELOPER_DIR"] ?? "/Applications/Xcode.app/Contents/Developer"
        guard dlopen("/Library/Developer/PrivateFrameworks/CoreSimulator.framework/CoreSimulator", RTLD_NOW) != nil,
              dlopen(dev + "/../SharedFrameworks/SimulatorKit.framework/SimulatorKit", RTLD_NOW) != nil,
              let service = NSClassFromString("SimServiceContext") as? NSObject.Type,
              let context = service.perform(NSSelectorFromString("sharedServiceContextForDeveloperDir:error:"), with: dev, with: nil)?.takeUnretainedValue() as? NSObject,
              let set = context.perform(NSSelectorFromString("defaultDeviceSetWithError:"), with: nil)?.takeUnretainedValue() as? NSObject,
              let devices = set.value(forKey: "devices") as? [NSObject],
              let device = devices.first(where: { $0.value(forKey: "UDID") as? UUID == udid }),
              Self.runs(device),
              let io = device.get("io") else { throw EngineError.device }
        self.device = device
        self.io = io
        io.perform(NSSelectorFromString("updateIOPorts"))
        var turns = 0
        for port in io.value(forKey: "deviceIOPorts") as? [NSObject] ?? [] {
            guard port.get("portIdentifier") as? String == "com.apple.framebuffer.display",
                  let desc = port.get("descriptor"), desc.responds(to: #selector(Framebuffer.listen)),
                  let properties = desc.get("screenProperties") as AnyObject?,
                  properties.panelType?() == 0, let screen = properties.panelID?() else { continue }
            turns = Self.turns(properties)
            panels.append(Panel(screen: screen, descriptor: desc, surface: desc.get("framebufferSurface") as? IOSurface))
        }
        guard !panels.isEmpty else { throw EngineError.display }
        lit = panels.firstIndex { !$0.dark } ?? 0
        at = Place(screen: panels[lit].screen, turns: turns)
    }

    // What it shows now, as it stands in the panel.
    var surface: IOSurface? { panels[lit].surface }

    private static func runs(_ device: NSObject) -> Bool { device.value(forKey: "stateString") as? String == "Booted" }
    var runs: Bool { Self.runs(device) }

    // UIInterfaceOrientation, seen from the panel.
    private static func turns(_ properties: AnyObject?) -> Int {
        [2: 2, 3: 1, 4: 3][properties?.orientation?() ?? 1] ?? 0
    }

    func start(_ present: @escaping (IOSurface, Int, UInt64) -> Void) {
        queue.sync {
            func show(_ time: UInt64) {
                if let surface = panels[lit].surface { present(surface, at.turns, time) }
            }
            func updated(_ i: Int) {
                let time = micros()
                if panels.count > 1, panels[lit].dark, let other = panels.firstIndex(where: { !$0.dark }) {
                    lit = other
                    lock.withLock { at.screen = panels[other].screen }
                    show(time)
                } else if i == lit { show(time) }
            }
            for i in panels.indices {
                let display: AnyObject = panels[i].descriptor
                display.listen!(UUID(), queue, { updated(i) }, { [self] surface, masked in
                    panels[i].surface = surface ?? masked
                    updated(i)
                }, { [self] properties in
                    let turns = Self.turns(properties) // of the device: a panel tells it before it lights up
                    guard turns != at.turns else { return }
                    lock.withLock { at.turns = turns }
                    show(micros())
                })
            }
            // Seed the first picture even when the display is idle.
            show(micros())
        }
    }
}
