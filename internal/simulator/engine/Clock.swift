import Foundation

// The simulator's frame clock. It has no screen to follow: each frame starts at an
// exact multiple of 1/60 s of the Mac's own clock.
enum Beat {
    static let period = 1e6 / 60
    // The app takes the touches of a frame about 0.5 ms before it starts. One sent
    // later waits for the next frame. Leave a little time for a late timer.
    static let touch = 2000.0

    // The start of the frame that runs at this time.
    static func start(_ t: Double) -> Double { (t / period).rounded(.down) * period }

    // The next moment to send a touch.
    static func next(after at: UInt64) -> UInt64 {
        UInt64(start(Double(at) + touch) + period - touch)
    }
}
