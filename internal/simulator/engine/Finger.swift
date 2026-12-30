import Foundation

// Plays the finger back once per simulator frame. Its samples arrive in clumps,
// so playback has a clock of its own. At the tightest of the last four frames it
// aims to have a little left: slower when less was, faster when more. Positions
// between two samples are interpolated. It never goes past the newest sample:
// then the finger waits.
struct Finger {
    static let reserve = 2_000.0, softness = 40_000.0
    private(set) var position: Touch?
    private(set) var clock = 0.0
    private var samples = [Touch]()
    private var left = [Double]() // to play after each of the last frames
    private var tapping = false

    // Returns what has to go out right away: a begin, or the end of a tap.
    mutating func add(_ sample: Touch) -> [Touch] {
        var t = sample
        if t.phase == 0 {
            let old = lift()
            samples = [t]
            position = t
            clock = Double(t.time)
            left = []
            tapping = true
            return (old.map { [$0] } ?? []) + [t]
        }
        guard position != nil, let last = samples.last, last.phase != 2 else { return [] }
        if t.phase == 2 && tapping {
            position = nil
            return [t]
        }
        tapping = false
        t.time = max(t.time, last.time + 1)
        // A resting finger sends nothing. It starts again from where it lay.
        if t.time - last.time > 40_000 {
            clock = max(clock, Double(t.time) - Beat.period)
            left = []
        }
        samples.append(t)
        return []
    }

    mutating func play() -> Touch? {
        guard let old = position, let newest = samples.last else { return nil }
        left = left.suffix(3) + [Double(newest.time) - clock - Beat.period]
        let speed = min(1.5, max(newest.phase == 2 ? 1 : 0.5, 1 + (left.min()! - Self.reserve) / Self.softness))
        let step = min(Double(newest.time) - clock, speed * Beat.period)
        clock += step
        left = left.map { $0 - (step - Beat.period) }
        while samples.count > 1, Double(samples[1].time) <= clock { samples.removeFirst() }
        var t = samples[0]
        if t.phase == 2 {
            position = nil
            return t
        }
        if samples.count > 1 {
            let b = samples[1], start = max(Double(t.time), Double(b.time) - Beat.period)
            let f = min(1, max(0, (clock - start) / (Double(b.time) - start)))
            t.x += (b.x - t.x) * f
            t.y += (b.y - t.y) * f
            if let o = t.other, let p = b.other { t.other = .init(x: o.x + (p.x - o.x) * f, y: o.y + (p.y - o.y) * f) }
        }
        guard t.x != old.x || t.y != old.y || t.other != old.other else { return nil }
        t.phase = 1
        position = t
        return t
    }

    mutating func lift() -> Touch? {
        defer { position = nil }
        guard var t = position else { return nil }
        t.phase = 2
        return t
    }
}
