import Foundation
import IOSurface
import VideoToolbox

func wrap(_ surface: IOSurface) throws -> CVPixelBuffer {
    var buffer: Unmanaged<CVPixelBuffer>?
    guard CVPixelBufferCreateWithIOSurface(nil, surface, nil, &buffer) == 0,
          let buffer else { throw EngineError.buffer }
    return buffer.takeRetainedValue()
}

// Reuse CVPixelBuffer wrappers for the simulator's small IOSurface swapchain.
struct SurfaceCache {
    private var entries = [IOSurfaceID: CVPixelBuffer]()

    mutating func wrap(_ surface: IOSurface) throws -> CVPixelBuffer {
        let id = IOSurfaceGetID(surface)
        if let cached = entries[id] { return cached }
        if entries.count >= 8 { entries.removeAll(keepingCapacity: true) }
        let buffer = try sim_wrap(surface)
        entries[id] = buffer
        return buffer
    }

    mutating func clear() { entries.removeAll() }
}

private func sim_wrap(_ surface: IOSurface) throws -> CVPixelBuffer { try wrap(surface) }

// Set the compression session's output size. VideoToolbox does the resize
// during BGRA conversion, without another transfer or CPU pixel copy.
func outputSize(width: Int, height: Int, limit: Int) -> (Int, Int) {
    let ratio = min(1, Double(limit & ~1) / Double(max(width, height)))
    func even(_ n: Int) -> Int { max(2, 2 * Int((Double(n) * ratio / 2).rounded())) }
    return (even(width), even(height))
}

// Brings a sideways screen upright.
struct Turner {
    private var session: VTPixelRotationSession?
    private var pool: CVPixelBufferPool?
    private var shape = [0, 0, 0]

    mutating func turn(_ input: CVPixelBuffer, _ turns: Int) throws -> CVPixelBuffer {
        guard turns != 0 else { return input }
        let w = CVPixelBufferGetWidth(input), h = CVPixelBufferGetHeight(input)
        if shape != [w, h, turns] {
            VTPixelRotationSessionCreate(nil, &session)
            let rotation = [kVTRotation_CW90, kVTRotation_180, kVTRotation_CCW90][turns - 1]
            let attributes: [CFString: Any] = [
                kCVPixelBufferPixelFormatTypeKey: CVPixelBufferGetPixelFormatType(input),
                kCVPixelBufferWidthKey: turns == 2 ? w : h,
                kCVPixelBufferHeightKey: turns == 2 ? h : w,
                kCVPixelBufferIOSurfacePropertiesKey: [:] as CFDictionary,
            ]
            guard let session, VTSessionSetProperty(session, key: kVTPixelRotationPropertyKey_Rotation, value: rotation) == 0,
                  CVPixelBufferPoolCreate(nil, nil, attributes as CFDictionary, &pool) == 0 else { throw EngineError.buffer }
            shape = [w, h, turns]
        }
        var output: CVPixelBuffer?
        guard let session, let pool, CVPixelBufferPoolCreatePixelBuffer(nil, pool, &output) == 0, let output,
              VTPixelRotationSessionRotateImage(session, input, output) == 0 else { throw EngineError.buffer }
        return output
    }
}
