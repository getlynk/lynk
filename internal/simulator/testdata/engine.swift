import Foundation
import IOSurface

@main enum Tests {
    static func main() throws {
        precondition(outputSize(width: 1206, height: 2622, limit: 1392) == (640, 1392))
        precondition(outputSize(width: 1206, height: 2622, limit: 3000) == (1206, 2622))
        precondition(outputSize(width: 2622, height: 1206, limit: 1393) == (1392, 640))
        // The top right corner of the upright picture, on a panel that lies on its side.
        precondition(Place(screen: 3).panel(1, 0) == (1, 0) && Place(screen: 3, turns: 1).panel(1, 0) == (0, 0))
        precondition(Place(screen: 3, turns: 2).panel(1, 0) == (0, 1) && Place(screen: 3, turns: 3).panel(1, 0) == (1, 1))
        var latest = Latest<Int>()
        precondition(latest.offer(10) == 10)
        precondition(latest.offer(11) == nil && latest.offer(12) == nil)
        precondition(latest.finish() == 12)
        precondition(latest.offer(13) == nil && latest.finish() == 13)
        precondition(latest.finish() == nil && latest.offer(14) == 14)

        var packet = Data()
        packet.put(UInt32(26))
        packet.append(contentsOf: [2, 5])
        packet.put(UInt32.max)
        packet.put(Float(0.25).bitPattern)
        packet.put(Float(0.5).bitPattern)
        packet.put(UInt32.max - 999)
        packet.put(Float(0.75).bitPattern)
        packet.put(Float(1).bitPattern)
        var reader = Reader(), touches = [Touch]()
        let both = packet + packet
        for chunk in [both.prefix(2), both.dropFirst(2).prefix(8), both.dropFirst(10)] {
            try reader.feed(chunk) { touches.append(try Touch($0, now: 1 << 32)) }
        }
        precondition(touches.count == 2)
        for t in touches {
            precondition(t.phase == 1 && t.sequence == .max && t.x == 0.25 && t.y == 0.5 && t.time == (1 << 32) - 1000)
            precondition(t.other == .init(x: 0.75, y: 1))
        }
        for invalid: Float in [.nan, -.infinity, -0.2, 1.1] {
            var bad = packet.dropFirst(4).dropLast(4)
            bad.put(invalid.bitPattern)
            precondition((try? Touch(bad, now: 0)) == nil)
        }
        do {
            try reader.feed(Data([0, 1, 0, 1])) { _ in preconditionFailure() }
            preconditionFailure()
        } catch EngineError.message {}

        let picture = EncodedPicture(frame: 7, base: 7, key: true, annexB: Data([5]))
        let h = Header(epoch: 2, frame: 4294967500, input: 42, held: true)
        let bytes = h.message(picture)
        precondition(bytes == Data([
            0,0,0,28, 1,5,0,2, 0,0,0,7, 0,0,0,7, 0,0,0,204, 0,0,0,42, 0,0,0,1, 0,0,0, 5
        ]))
        changes()
        beat()
        even()
        gestures()
    }

    static func changes() {
        let surface = IOSurface(properties: [.width: 1206, .height: 2622, .bytesPerElement: 4])!
        var change = Change()
        precondition(change.seen(surface) == 1000 && change.seen(surface) == 0)
        // A caret, 6 x 60 source pixels, wherever it stands.
        for x in stride(from: 10, to: 1100, by: 37) {
            surface.lock(options: [], seed: nil)
            for y in 800..<860 { memset(surface.baseAddress + y * surface.bytesPerRow + x * 4, 255, 24) }
            surface.unlock(options: [], seed: nil)
            precondition(change.seen(surface) == 1 && change.seen(surface) == 0)
        }
    }

    static func beat() {
        for at in stride(from: 90_000_000.0, to: 90_060_000, by: 777) {
            let start = Beat.start(at), next = Double(Beat.next(after: UInt64(at)))
            precondition(start <= at && at - start < Beat.period)
            precondition(next > at - 1 && next <= at + Beat.period + 1)
            precondition(abs(Beat.start(next + Beat.touch + 5) - next - Beat.touch) < 1.1)
        }
    }

    static func touch(_ phase: UInt8, _ sequence: UInt32, _ y: Double, _ time: UInt64) -> Touch {
        var data = Data([2, phase])
        data.put(sequence)
        data.put(Float(0.5).bitPattern)
        data.put(Float(y).bitPattern)
        data.put(UInt32(time))
        data.put(UInt64(0))
        return try! Touch(data, now: time)
    }

    // A steady finger over an uneven network has to come out as even steps.
    static func even() {
        var finger = Finger(), next = 0, played = [Touch](), behind = [Double]()
        let start: UInt64 = 1_000_000
        let samples: [Touch] = (0..<150).map { i in
            let y = 0.9 - 0.005 * Double(i)
            return touch(i == 0 ? 0 : 1, UInt32(i), y, start + UInt64(i) * 16_700)
        }
        for i in 1...140 {
            let now = start + UInt64(Double(i) * Beat.period)
            while next < samples.count {
                let jitter = 3000 + UInt64(next * 7919 % 9000)
                if samples[next].time + jitter > now { break }
                _ = finger.add(samples[next])
                next += 1
            }
            if let t = finger.play() { played.append(t); behind.append(Double(now) - finger.clock) }
        }
        let late = zip(played.dropFirst(), played).map { $1.y - $0.y }.suffix(60)
        precondition(late.allSatisfy { abs($0 - 0.005) < 0.0009 })
        // Always a real position, and never an old one.
        precondition(behind.suffix(60).allSatisfy { $0 > 3000 && $0 < 40_000 })
    }

    static func gestures() {
        var finger = Finger()
        // A tap goes through at once.
        precondition(finger.add(touch(0, 1, 0.5, 1_000_000)).map(\.phase) == [0])
        precondition(finger.play() == nil)
        precondition(finger.add(touch(2, 2, 0.5, 1_060_000)).map(\.phase) == [2] && finger.position == nil)
        // A drag ends after its last move, where the finger left the glass.
        _ = finger.add(touch(0, 3, 0.5, 2_000_000))
        for i in 1...6 { _ = finger.add(touch(1, 3 + UInt32(i), 0.5 - 0.01 * Double(i), 2_000_000 + UInt64(i) * 16_000)) }
        precondition(finger.add(touch(2, 10, 0.44, 2_100_000)).isEmpty)
        var out = [Touch]()
        for _ in 1...12 { if let t = finger.play() { out.append(t) } }
        precondition(out.last!.phase == 2 && abs(out.last!.y - 0.44) < 1e-6 && out.dropLast().allSatisfy { $0.phase == 1 })
        precondition(zip(out.dropFirst(), out).allSatisfy { $0.y <= $1.y } && finger.position == nil)
        // After a rest the finger starts slowly from where it was, not from halfway.
        _ = finger.add(touch(0, 11, 0.5, 3_000_000))
        _ = finger.add(touch(1, 12, 0.4, 3_016_000))
        for _ in 0..<5 { _ = finger.play() }
        precondition(abs(finger.position!.y - 0.4) < 1e-6)
        _ = finger.add(touch(1, 13, 0.3, 4_000_000))
        precondition(finger.play()!.y < 0.4)
        for _ in 0..<5 { _ = finger.play() }
        precondition(abs(finger.position!.y - 0.3) < 1e-6)
        // A new begin first ends the old gesture.
        precondition(finger.add(touch(0, 14, 0.6, 4_100_000)).map(\.phase) == [2, 0])
        precondition(finger.lift()?.phase == 2 && finger.lift() == nil)
    }
}
