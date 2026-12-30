import Foundation

extension Data {
    mutating func put<T: FixedWidthInteger>(_ n: T) {
        Swift.withUnsafeBytes(of: n.bigEndian) { append(contentsOf: $0) }
    }

    func number(_ at: Int) -> UInt32 {
        withUnsafeBytes { $0.loadUnaligned(fromByteOffset: at, as: UInt32.self).bigEndian }
    }
}

struct Settings: Decodable {
    var bitrate: Int?
    var maxDimension: Int?
    var key: Bool?
    var codec: PictureCodec?
}

struct Touch {
    var phase: UInt8
    let sequence: UInt32
    var x, y: Double
    var time: UInt64
    var other: Other? // the second finger, while it is down
    struct Other: Equatable { var x, y: Double }

    init(_ data: Data, now: UInt64) throws {
        guard data.count == 26 else { throw EngineError.message }
        phase = data[data.startIndex + 1] & 3
        sequence = data.number(2)
        func at(_ i: Int) -> Double { Double(Float(bitPattern: data.number(i))) }
        x = at(6)
        y = at(10)
        if data[data.startIndex + 1] & 4 != 0 { other = Other(x: at(18), y: at(22)) }
        // The wire has the low 32 bits of this Mac's clock.
        let ago = Int32(bitPattern: UInt32(truncatingIfNeeded: now) &- data.number(14))
        time = UInt64(max(0, Int64(now) - Int64(ago)))
        guard phase <= 2, [x, y, other?.x ?? 0, other?.y ?? 0].allSatisfy((0...1).contains) else { throw EngineError.message }
    }
}

struct Reader {
    private var bytes = Data()

    mutating func feed(_ data: Data, handle: (Data) throws -> Void) throws {
        bytes.append(data)
        while bytes.count >= 4 {
            let length = Int(bytes.number(0))
            guard (1...65536).contains(length) else { throw EngineError.message }
            guard bytes.count >= length + 4 else { return }
            try handle(bytes.dropFirst(4).prefix(length))
            bytes.removeFirst(length + 4)
        }
    }
}

struct Stamp {
    var sequence: UInt32 = 0
    var time: UInt64 = 0
}

struct Header {
    let epoch: UInt16
    let frame: UInt64
    let input: UInt32
    var held = false

    func message(_ p: EncodedPicture) -> Data {
        var data = Data(capacity: 31 + p.annexB.count)
        data.put(UInt32(27 + p.annexB.count))
        data.append(1)
        data.append((p.key ? 1 : 0) | (held ? 4 : 0))
        data.put(epoch)
        data.put(p.frame)
        data.put(p.base)
        data.put(UInt32(truncatingIfNeeded: frame))
        data.put(input)
        data.put(UInt32(p.annexB.count))
        data.append(contentsOf: [0, 0, 0]) // index, k, n
        data.append(p.annexB)
        return data
    }
}
