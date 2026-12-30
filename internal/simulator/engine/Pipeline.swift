import Foundation
import IOSurface
import VideoToolbox

// A picture stays in flight until stdout accepts its last byte.
struct Latest<T> {
    private var pending: T?
    private(set) var busy = false

    mutating func offer(_ value: T) -> T? {
        if !busy {
            busy = true
            return value
        }
        pending = value
        return nil
    }

    mutating func finish() -> T? {
        defer { busy = pending != nil; pending = nil }
        return pending
    }
}

// Shared by the input and display queues: the simulator's frame clock, and which
// finger sample a picture can contain.
final class Timeline {
    private let lock = NSLock()
    private var last = Stamp()
    private var waiting = [Stamp]()

    func sent(_ sequence: UInt32) {
        lock.withLock {
            waiting.append(Stamp(sequence: sequence, time: micros()))
            if waiting.count > 4096 { waiting.removeFirst() }
        }
    }

    func frame(_ t: UInt64) -> UInt64 { UInt64(Beat.start(Double(t))) }

    func capture(_ t: UInt64) -> UInt32 {
        lock.withLock {
            let taken = UInt64(max(0, Beat.start(Double(t)) - 500))
            var n = 0
            for sample in waiting {
                if sample.time > taken { break }
                last = sample
                n += 1
            }
            waiting.removeFirst(n)
            return last.sequence
        }
    }
}

private struct Picture {
    let surface: IOSurface
    let turns: Int
    var capture: UInt64
    let input: UInt32
    var held = false
}

final class Pipeline {
    let timeline = Timeline()
    private let queue: DispatchQueue
    private let writer = DispatchQueue(label: "pipe", qos: .userInteractive)
    private let failure: () -> Void
    private var latest = Latest<Picture>()
    private var change = Change()
    private var opened: UInt64 = 0, sent = false
    private var held: Picture?, recent: Picture?, holds = 0, deadline: UInt64 = 0
    private var bitrate = 6_000_000, dimension = 1392
    private var width = 0, height = 0, turns = 0
    private var turner = Turner()
    private var key = true
    private var epoch: UInt16 = 0
    private var frame: UInt32 = 0
    private var encoder: PictureEncoder?
    private var surfaces = SurfaceCache()
    private var codec = PictureCodec.h264
    var makeEncoder: (Int, Int, Int, Int, PictureCodec, @escaping (EncodedPicture) -> Void) throws -> PictureEncoder = {
        try PictureEncoder(width: $0, height: $1, bitrate: $2, fps: $3, codec: $4, keepAwake: true, output: $5)
    }
    private var header: Header?

    init(queue: DispatchQueue, failure: @escaping () -> Void) {
        self.queue = queue
        self.failure = failure
    }

    func configure(_ s: Settings) {
        queue.async { [self] in
            if let b = s.bitrate, (1...100_000_000).contains(b) { bitrate = b }
            if let n = s.maxDimension, (64...8192).contains(n), dimension != n {
                dimension = n
                width = 0
            }
            if let c = s.codec, c != codec {
                codec = c
                width = 0
            }
            if s.key == true { key = true }
            // Nothing new comes from a still screen, so it goes out once more.
            guard width == 0 || key, encoder != nil else { return }
            queue.asyncAfter(deadline: .now() + .milliseconds(50)) { [self] in
                guard width == 0 || key, var last = recent else { return }
                last.capture = micros()
                offer(last)
            }
        }
    }

    // The simulator updates its surface twice per frame, about 4 ms apart, and
    // one of the two carries the frame's animation. Send one picture per frame:
    // at once if much of the screen changed, else with the second update.
    func present(_ surface: IOSurface, turns: Int = 0, at t: UInt64) {
        let first = t - opened > 9000
        if first {
            opened = t
            sent = false
        }
        let changed = change.seen(surface)
        let picture = Picture(surface: surface, turns: turns, capture: t, input: timeline.capture(t))
        if !sent && (changed > 20 || (!first && (changed > 0 || held != nil))) {
            send(picture)
        } else {
            // The grid can miss something small, so nothing is dropped for good.
            hold(picture, !sent && changed > 0 ? 6 : 20)
        }
    }

    private func hold(_ picture: Picture, _ ms: UInt64) {
        let until = micros() + ms * 1000
        if held == nil || until < deadline {
            deadline = until
            holds += 1
            let id = holds
            queue.asyncAfter(deadline: DispatchTime(uptimeNanoseconds: until * 1000)) { [self] in
                guard id == holds, var last = held else { return }
                last.held = true
                send(last)
            }
        }
        held = picture
    }

    private func send(_ picture: Picture) {
        held = nil
        recent = picture
        sent = true
        offer(picture)
    }

    private func offer(_ picture: Picture) {
        if let next = latest.offer(picture) { submit(next) }
    }

    private var appliedRate = 0

    private func submit(_ picture: Picture) {
        do {
            let s = picture.surface
            let reset = width != s.width || height != s.height || turns != picture.turns
            if reset {
                width = s.width
                height = s.height
                turns = picture.turns
                surfaces.clear()
                encoder?.invalidate()
            }
            let input = try turner.turn(surfaces.wrap(s), turns)
            if reset {
                let (w, h) = outputSize(width: CVPixelBufferGetWidth(input), height: CVPixelBufferGetHeight(input), limit: dimension)
                epoch &+= 1
                key = true
                encoder = try makeEncoder(w, h, bitrate, 60, codec) { [self] output in
                    queue.async { self.encoded(output) }
                }
                encoder!.dropped = { [self] in
                    queue.async { [self] in
                        // Only emitted pictures consume a wire frame number.
                        frame &-= 1
                        if let next = latest.finish() { submit(next) }
                    }
                }
                appliedRate = bitrate
            }
            if appliedRate != bitrate {
                encoder?.setBitrate(bitrate)
                appliedRate = bitrate
            }
            header = Header(epoch: epoch, frame: timeline.frame(picture.capture), input: picture.input, held: picture.held)
            frame &+= 1
            encoder!.encode(input, frame: frame, forceKey: key)
            key = false
        } catch {
            fputs("Picture submission failed: \(error)\n", stderr)
            failure()
        }
    }

    private func encoded(_ output: EncodedPicture) {
        let h = header!
        writer.async { [self] in
            write(h.message(output))
            queue.async { [self] in
                if let next = latest.finish() { submit(next) }
            }
        }
    }

    private func write(_ packet: Data) {
        do { try FileHandle.standardOutput.write(contentsOf: packet) }
        catch { failure() }
    }
}
