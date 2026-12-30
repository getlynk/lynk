import Foundation
import IOSurface

// How much an update changed, in thousandths of the screen. Samples every 28th
// row and every 6th pixel across it so sequential reads hit ~4.5x fewer cache
// lines while still catching a 6x60 caret anywhere on screen. First look is 1000.
struct Change {
    private static let yStep = 28
    private static let xStep = 6
    private var previous = [UInt32]()

    mutating func seen(_ surface: IOSurface) -> Int {
        let w = surface.width, h = surface.height
        let rows = max(1, h / Self.yStep)
        let cols = (w + Self.xStep - 1) / Self.xStep
        let count = rows * cols
        guard surface.bytesPerElement == 4, count > 0,
              surface.lock(options: .readOnly, seed: nil) == 0 else { return 1000 }
        defer { surface.unlock(options: .readOnly, seed: nil) }
        let first = previous.count != count
        if first { previous = [UInt32](repeating: 0, count: count) }
        let strideU32 = surface.bytesPerRow >> 2
        let yOffset = min(Self.yStep / 2, h - 1)
        let pixels = surface.baseAddress.assumingMemoryBound(to: UInt32.self)
        var changed = 0
        previous.withUnsafeMutableBufferPointer { prev in
            var idx = 0
            for ry in 0..<rows {
                let row = pixels + min(ry * Self.yStep + yOffset, h - 1) * strideU32
                var x = 0
                while x < w {
                    let v = row[x]
                    if prev[idx] != v {
                        prev[idx] = v
                        changed += 1
                    }
                    idx += 1
                    x += Self.xStep
                }
            }
        }
        if first { return 1000 }
        return changed == 0 ? 0 : max(1, changed * 1000 / count)
    }
}
