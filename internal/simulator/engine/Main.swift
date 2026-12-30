import Foundation

// All finger state, including shutdown, belongs to the input queue.
private final class Input: @unchecked Sendable {
    let queue = DispatchQueue(label: "touch", qos: .userInteractive)
    let send: SendTouch
    var finger = Finger()
    private var down: Touch? // the last that arrived, until its end does
    private var beating = false
    // An ordinary timer may come a millisecond late.
    private lazy var timer = DispatchSource.makeTimerSource(flags: .strict, queue: queue)
    var finish: CheckedContinuation<Int32, Never>?
    var reader = Reader()

    init(send: @escaping SendTouch) { self.send = send }

    func stop(_ code: Int32) {
        guard let finish else { return }
        self.finish = nil
        if var t = down {
            t.phase = 2
            _ = send(t)
        }
        finish.resume(returning: code)
    }

    private func deliver(_ t: Touch, _ timeline: Timeline) throws {
        guard send(t) else { throw EngineError.hid }
        down = t.phase == 2 ? nil : t
        timeline.sent(t.sequence)
    }

    private func beat(_ timeline: Timeline) {
        beating = finger.position != nil && finish != nil
        guard beating else { return }
        let at = Beat.next(after: micros() + 1000)
        timer.setEventHandler { [self] in
            guard finish != nil else { return }
            do {
                if let t = finger.play() { try deliver(t, timeline) }
                beat(timeline)
            } catch {
                fputs("Touch delivery failed\n", stderr)
                stop(1)
            }
        }
        timer.schedule(deadline: DispatchTime(uptimeNanoseconds: at * 1000), leeway: .nanoseconds(0))
        timer.activate()
    }

    func receive(_ pipeline: Pipeline) {
        guard finish != nil else { return }
        var buffer = [UInt8](repeating: 0, count: 4096)
        let n = read(STDIN_FILENO, &buffer, buffer.count)
        if n == 0 { return stop(0) }
        if n < 0 {
            if errno == EINTR || errno == EAGAIN { return }
            return stop(1)
        }
        do {
            try reader.feed(Data(buffer.prefix(n))) { body in
                switch body.first {
                case 2:
                    for t in finger.add(try Touch(body, now: micros())) { try deliver(t, pipeline.timeline) }
                    if !beating { beat(pipeline.timeline) }
                case 6:
                    pipeline.configure(try JSONDecoder().decode(Settings.self, from: body.dropFirst()))
                default: throw EngineError.message
                }
            }
        } catch {
            fputs("Invalid command or touch delivery failed\n", stderr)
            return stop(1)
        }
    }
}

@main enum Engine {
    static func main() async {
        let arguments = CommandLine.arguments
        guard arguments.count == 2 || arguments.count == 3 && arguments[2] == "still", let id = UUID(uuidString: arguments[1]) else {
            fputs("Give the ID of a simulator\n", stderr)
            exit(2)
        }
        do {
            let display = try Display(id)
            if arguments.count == 3 {
                try FileHandle.standardOutput.write(contentsOf: still(display))
                exit(0)
            }
            let input = Input(send: try await touchSender(display, id))
            let pipeline = Pipeline(queue: display.queue) { input.queue.async { input.stop(1) } }
            signal(SIGPIPE, SIG_IGN)
            signal(SIGTERM, SIG_IGN)
            let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: input.queue)
            term.setEventHandler { input.stop(0) }
            let commands = DispatchSource.makeReadSource(fileDescriptor: STDIN_FILENO, queue: input.queue)
            commands.setEventHandler { input.receive(pipeline) }
            let watch = DispatchSource.makeTimerSource(queue: input.queue)
            watch.schedule(deadline: .now() + 1, repeating: 1)
            watch.setEventHandler { if !display.runs { input.stop(0) } }
            let code = await withCheckedContinuation { continuation in
                input.finish = continuation
                term.resume()
                commands.resume()
                watch.resume()
                display.start { pipeline.present($0, turns: $1, at: $2) }
            }
            withExtendedLifetime((term, commands, watch, display)) { exit(code) }
        } catch {
            fputs("Could not start: \(error)\n", stderr)
            exit(1)
        }
    }
}
