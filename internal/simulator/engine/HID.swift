// CoreDevice Swift ABI and service routing adapted from serve-sim. See NOTICE.md.
import Foundation

// Use the framework's metadata, including the real async context descriptor.
// These declarations only describe calls. Never instantiate the proxy classes.
private protocol Connection {}
private protocol Service {}
@_silgen_name("$s10CoreDevice0B7ManagerC6sharedACvgZ")
private func shared() -> Manager
@_silgen_name("$s10CoreDevice0aB7ServiceV16sharedConnectionAA0abcE0_pvgZ")
private func connection() -> any Connection
@_silgen_name("$s10CoreDevice0B15VisibilityClassO8allCasesSayACGvgZ")
private func visibilityClasses() -> UnsafeRawPointer

private class Manager {
    @_silgen_name("$s10CoreDevice0B7ManagerC17serviceConnection07allowedB17VisibilityClassesAcA0ab7ServiceE0_p_ShyAA0bG5ClassOGtcfC")
    static func create(_ connection: __owned any Connection, _ allowed: __owned AnyObject) -> Manager
    @_silgen_name("$s10CoreDevice0B7ManagerC16fullyInitializedSbvgTj")
    final func ready() -> Bool
    @_silgen_name("$s10CoreDevice0B7ManagerC10allDevicesSayAA06RemoteB0CGyF")
    final func devices() -> [Remote]
}

private func symbol(_ name: String) throws -> UnsafeRawPointer {
    guard let p = dlsym(UnsafeMutableRawPointer(bitPattern: -2), name) else { throw EngineError.hid }
    return UnsafeRawPointer(p)
}

private func makeManager<T: Hashable>(_ visibility: T.Type) throws -> Manager {
    _ = shared()
    let manager = unsafeBitCast(try symbol("$s10CoreDevice0B7ManagerCN"), to: Manager.Type.self)
    let all = unsafeBitCast(visibilityClasses(), to: [T].self)
    // The allocating initializer consumes the Set's one retained word.
    let allowed = unsafeBitCast(Set(all), to: AnyObject.self)
    return manager.create(connection(), allowed)
}

private class Remote {
    @_silgen_name("$s10CoreDevice06RemoteB0C16deviceIdentifier10Foundation4UUIDVvgTj")
    final func id() -> UUID
    @_silgen_name("$s10CoreDevice06RemoteB0C17getImplementation3for12ProtocolTypeQzAA22CapabilityStaticMemberVyxG_tYaKAA0bI0RzlFTj")
    final func implementation(_ result: UnsafeMutableRawPointer, _ member: UnsafeRawPointer,
                              _ type: UnsafeRawPointer, _ witness: UnsafeRawPointer) async throws

    func open(_ type: String, _ witness: String) async throws -> any Service {
        let slot = UnsafeMutablePointer<any Service>.allocate(capacity: 1)
        defer { slot.deallocate() }
        // The generic CapabilityStaticMember is empty but passed indirectly.
        let member = UnsafeMutablePointer<UInt8>.allocate(capacity: 1)
        defer { member.deallocate() }
        try await implementation(slot, member, symbol(type), symbol(witness))
        return slot.move()
    }
}

typealias SendTouch = (Touch) -> Bool

func touchSender(_ display: Display, _ id: UUID) async throws -> SendTouch {
    let send = try await panelSender(display, id)
    var place = display.place, held = false, other: Touch.Other?
    return { t in
        // A finger ends on the panel it began on.
        if !held { place = display.place }
        held = t.phase != 2
        func contact(_ x: Double, _ y: Double, _ down: Bool) -> Contact {
            let (x, y) = place.panel(x, y)
            return Contact(x: x, y: y, down: down)
        }
        var contacts = [contact(t.x, t.y, held)]
        if let o = t.other ?? other { contacts.append(contact(o.x, o.y, held && t.other != nil)) }
        other = held ? t.other : nil
        return send(place.screen, contacts)
    }
}

private typealias SendPanel = (_ screen: UInt32, _ contacts: [Contact]) -> Bool

private func panelSender(_ display: Display, _ id: UUID) async throws -> SendPanel {
    do {
        let metadata = try symbol("$s10CoreDevice0B15VisibilityClassON")
        guard let type = unsafeBitCast(metadata, to: Any.Type.self) as? any Hashable.Type else { throw EngineError.hid }
        let manager = try makeManager(type)
        for _ in 0..<100 where !manager.ready() { try await Task.sleep(nanoseconds: 10_000_000) }
        guard let device = manager.devices().first(where: { $0.id() == id }) else { throw EngineError.hid }
        var digitizer = try await device.open("$s10CoreDevice29UniversalHIDServiceCapabilityVN",
                                             "$s10CoreDevice29UniversalHIDServiceCapabilityVAA0bE0AAWP")
        // Guest HID delivery begins only after the keyboard service opens.
        let keyboard = try await device.open("$s10CoreDevice21KeyboardHIDCapabilityVN",
                                            "$s10CoreDevice21KeyboardHIDCapabilityVAA0B10CapabilityAAWP")
        fputs("CoreDevice HID\n", stderr)
        return { screen, contacts in
            withExtendedLifetime((manager, keyboard)) {
                withUnsafeMutablePointer(to: &digitizer) {
                    sendDigitizer($0, 0x100 + screen, contacts, Int32(contacts.count))
                }
            }
        }
    } catch {
        fputs("Indigo HID\n", stderr)
        return try indigo(display.device)
    }
}

// The older way in. It takes one finger here.
private func indigo(_ device: NSObject) throws -> SendPanel {
    typealias Create = @convention(c) (AnyObject, Selector, AnyObject, AutoreleasingUnsafeMutablePointer<NSError?>) -> AnyObject?
    typealias Mouse = @convention(c) (UnsafePointer<CGPoint>, UnsafePointer<CGPoint>?, UInt32, Int32, CGFloat, CGFloat, UInt32) -> UnsafeMutableRawPointer?
    typealias Send = @convention(c) (AnyObject, Selector, UnsafeMutableRawPointer, ObjCBool, AnyObject?, AnyObject?) -> Void
    let create = NSSelectorFromString("initWithDevice:error:")
    let send = NSSelectorFromString("sendWithMessage:freeWhenDone:completionQueue:completion:")
    var error: NSError?
    guard let type = NSClassFromString("_TtC12SimulatorKit24SimDeviceLegacyHIDClient"),
          let initializer = class_getMethodImplementation(type, create),
          let client = unsafeBitCast(initializer, to: Create.self)(type.alloc(), create, device, &error),
          let deliver = class_getMethodImplementation(type, send) else { throw EngineError.hid }
    let mouse = unsafeBitCast(try symbol("IndigoHIDMessageForMouseNSEvent"), to: Mouse.self)
    return { _, contacts in
        var point = CGPoint(x: contacts[0].x, y: contacts[0].y)
        guard let message = mouse(&point, nil, 0x32, contacts[0].down ? 1 : 2, 1, 1, 0) else { return false }
        unsafeBitCast(deliver, to: Send.self)(client, send, message, true, nil, nil)
        return true
    }
}
