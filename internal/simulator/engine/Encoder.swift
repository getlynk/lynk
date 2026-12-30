import Foundation
import VideoToolbox

enum PictureCodec: String, Decodable {
    case h264, hevc
}

struct EncodedPicture {
    let frame: UInt32
    let base: UInt32
    let key: Bool
    let annexB: Data
}

enum PictureError: Error {
    case malformed
    case videoToolbox(OSStatus)
}

// H.264 7.3.2.1 and Annex E. Preserve the SPS (including crop, colour and
// timing) up to the bitstream restriction, then replace only its queue bounds.
struct PictureSPS {
    private var bits: [UInt8] = []
    private var pos = 0
    private(set) var refs = 0
    private(set) var reorder: Int?
    private(set) var buffering: Int?
    private var prefix = 0
    private var insertVUI = false
    private var insertRestriction = false

    private mutating func read(_ n: Int = 1) throws -> Int {
        guard pos + n <= bits.count else { throw PictureError.malformed }
        defer { pos += n }
        return bits[pos..<(pos+n)].reduce(0) { ($0 << 1) | Int($1) }
    }

    private mutating func ue() throws -> Int {
        var zeros = 0
        while try read() == 0 {
            zeros += 1
            if zeros > 31 { throw PictureError.malformed }
        }
        return try (1 << zeros) - 1 + read(zeros)
    }

    private mutating func hrd() throws {
        let count = try ue()
        guard count < 32 else { throw PictureError.malformed }
        _ = try read(8)
        for _ in 0...count {
            _ = try ue()
            _ = try ue()
            _ = try read()
        }
        _ = try read(20)
    }

    init(_ nal: Data) throws {
        guard let header = nal.first, header & 0x9f == 7, nal.count <= 4096 else {
            throw PictureError.malformed
        }
        var zeros = 0
        for byte in nal.dropFirst() {
            if zeros == 2 && byte == 3 {
                zeros = 0
                continue
            }
            for i in (0..<8).reversed() { bits.append((byte >> i) & 1) }
            zeros = byte == 0 ? zeros + 1 : 0
        }
        let profile = try read(8)
        _ = try read(16)
        _ = try ue()
        if profile == 100 {
            // VideoToolbox High, 4:2:0, no custom scaling lists.
            guard try ue() == 1 else { throw PictureError.malformed }
            _ = try ue()
            _ = try ue()
            _ = try read()
            guard try read() == 0 else { throw PictureError.malformed }
        } else if profile != 66 && profile != 77 {
            throw PictureError.malformed
        }
        _ = try ue()
        switch try ue() {
        case 0: _ = try ue()
        case 1:
            _ = try read()
            _ = try ue() // signed Exp-Golomb has the same code length
            _ = try ue()
            let cycle = try ue()
            guard cycle < 256 else { throw PictureError.malformed }
            for _ in 0..<cycle { _ = try ue() }
        case 2: break
        default: throw PictureError.malformed
        }
        refs = try ue()
        guard (1...16).contains(refs) else { throw PictureError.malformed }
        _ = try read()
        _ = try ue()
        _ = try ue()
        if try read() == 0 { _ = try read() }
        _ = try read()
        if try read() == 1 {
            for _ in 0..<4 { _ = try ue() }
        }
        prefix = pos
        insertVUI = try read() == 0
        if !insertVUI {
            if try read() == 1, try read(8) == 255 { _ = try read(32) }
            if try read() == 1 { _ = try read() }
            if try read() == 1 {
                _ = try read(4)
                if try read() == 1 { _ = try read(24) }
            }
            if try read() == 1 {
                _ = try ue()
                _ = try ue()
            }
            if try read() == 1 {
                _ = try read(32)
                _ = try read(32)
                _ = try read()
            }
            let nalHRD = try read()
            if nalHRD == 1 { try hrd() }
            let vclHRD = try read()
            if vclHRD == 1 { try hrd() }
            if nalHRD + vclHRD != 0 { _ = try read() }
            _ = try read()
            prefix = pos
            insertRestriction = try read() == 0
            if !insertRestriction {
                _ = try read()
                for _ in 0..<4 { _ = try ue() }
                prefix = pos
                reorder = try ue()
                buffering = try ue()
            }
        }
        guard try read() == 1, bits.count - pos < 8, try read(bits.count - pos) == 0 else {
            throw PictureError.malformed
        }
    }

    func immediate(header: UInt8) -> Data {
        var out = Array(bits.prefix(prefix))
        func appendUE(_ value: Int) {
            let code = value + 1
            let n = Int.bitWidth - code.leadingZeroBitCount
            out += repeatElement(0, count: n - 1)
            for i in (0..<n).reversed() { out.append(UInt8((code >> i) & 1)) }
        }
        if insertVUI { out += [1, 0, 0, 0, 0, 0, 0, 0, 0] }
        if insertVUI || insertRestriction {
            out += [1, 1] // restriction, motion vectors over picture boundaries
            for value in [2, 1, 16, 16] { appendUE(value) }
        }
        appendUE(0)
        appendUE(refs)
        out.append(1)
        while !out.count.isMultiple(of: 8) { out.append(0) }
        var nal = Data([header])
        var zeros = 0
        for i in stride(from: 0, to: out.count, by: 8) {
            let byte = out[i..<(i+8)].reduce(UInt8(0)) { ($0 << 1) | $1 }
            if zeros == 2 && byte <= 3 {
                nal.append(3)
                zeros = 0
            }
            nal.append(byte)
            zeros = byte == 0 ? zeros + 1 : 0
        }
        return nal
    }
}

enum PictureNAL {
    static let start: [UInt8] = [0, 0, 0, 1]

    // VideoToolbox emits four-byte big-endian lengths. Replace in place
    // after the single copy from its (possibly segmented) block buffer.
    static func delimit(_ data: inout Data, from offset: Int) throws {
        try data.withUnsafeMutableBytes { (bytes: UnsafeMutableRawBufferPointer) in
            var i = offset
            guard i >= 0, i < bytes.count else { throw PictureError.malformed }
            while i < bytes.count {
                guard bytes.count - i >= 4 else { throw PictureError.malformed }
                let size = Int(UInt32(bigEndian: bytes.loadUnaligned(fromByteOffset: i, as: UInt32.self)))
                guard size > 0, size <= bytes.count - i - 4 else { throw PictureError.malformed }
                bytes.storeBytes(of: UInt32(1).bigEndian, toByteOffset: i, as: UInt32.self)
                i += size + 4
            }
        }
    }

    static func pack(_ sample: CMSampleBuffer, key: Bool, codec: PictureCodec = .h264) throws -> Data {
        guard let buffer = sample.dataBuffer else { throw PictureError.malformed }
        let size = CMBlockBufferGetDataLength(buffer)
        guard size > 0 else { throw PictureError.malformed }
        var data = Data(capacity: size + 160)
        if key {
            guard let format = sample.formatDescription else { throw PictureError.malformed }
            var count = 1
            var index = 0
            while index < count {
                var pointer: UnsafePointer<UInt8>?
                var length = 0
                var width: Int32 = 0
                let status: OSStatus
                if codec == .hevc {
                    status = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(format,
                        parameterSetIndex: index, parameterSetPointerOut: &pointer,
                        parameterSetSizeOut: &length, parameterSetCountOut: &count,
                        nalUnitHeaderLengthOut: &width)
                } else {
                    status = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(format,
                        parameterSetIndex: index, parameterSetPointerOut: &pointer,
                        parameterSetSizeOut: &length, parameterSetCountOut: &count,
                        nalUnitHeaderLengthOut: &width)
                }
                guard status == noErr, width == 4, let pointer, length > 0 else {
                    throw PictureError.malformed
                }
                data.append(contentsOf: start)
                if codec == .h264 && pointer[0] & 31 == 7 {
                    let sps = try PictureSPS(Data(bytes: pointer, count: length))
                    data.append(sps.immediate(header: pointer[0]))
                } else {
                    data.append(pointer, count: length)
                }
                index += 1
            }
        }
        let offset = data.count
        data.count += size
        let status = data.withUnsafeMutableBytes { bytes in
            CMBlockBufferCopyDataBytes(buffer, atOffset: 0, dataLength: size,
                destination: bytes.baseAddress!.advanced(by: offset))
        }
        guard status == noErr else { throw PictureError.videoToolbox(status) }
        try delimit(&data, from: offset)
        return data
    }
}

// Keeps the Apple Video Encoder (AVE) clock in its high P-state during active
// motion by submitting phase-locked dummy frames strictly in the idle gap
// between 60 Hz pictures (+5.5 ms and +10.5 ms), leaving >= 4 ms clear before
// the next picture. Goes completely idle when the screen stops changing.
private final class EncoderKeepAwake: @unchecked Sendable {
    private let queue = DispatchQueue(label: "encoder-keepawake", qos: .userInteractive)
    private let lock = NSLock()
    private let session: VTCompressionSession
    private let buffer: CVPixelBuffer
    private var generation: UInt64 = 0
    private var inFlight = false
    private var invalidated = false
    private var lastFrameNs: UInt64 = 0
    private var tick: Int64 = 0

    init?() {
        var created: VTCompressionSession?
        let spec = [kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: true] as CFDictionary
        guard VTCompressionSessionCreate(allocator: nil, width: 1280, height: 720,
            codecType: kCMVideoCodecType_H264, encoderSpecification: spec,
            imageBufferAttributes: nil, compressedDataAllocator: nil, outputCallback: nil,
            refcon: nil, compressionSessionOut: &created) == noErr, let created else { return nil }
        VTSessionSetProperty(created, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(created, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(created, key: kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality, value: kCFBooleanTrue)
        VTSessionSetProperty(created, key: kVTCompressionPropertyKey_ProfileLevel, value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel)
        VTSessionSetProperty(created, key: kVTCompressionPropertyKey_AverageBitRate, value: 1_000_000 as CFNumber)
        guard VTCompressionSessionPrepareToEncodeFrames(created) == noErr else {
            VTCompressionSessionInvalidate(created)
            return nil
        }
        var pb: CVPixelBuffer?
        let attrs = [kCVPixelBufferIOSurfacePropertiesKey: [:] as NSDictionary] as CFDictionary
        guard CVPixelBufferCreate(nil, 1280, 720, kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange, attrs, &pb) == noErr,
              let pb else {
            VTCompressionSessionInvalidate(created)
            return nil
        }
        session = created
        buffer = pb
    }

    func beginFrame(at ns: UInt64) {
        lock.withLock {
            inFlight = true
            generation &+= 1
        }
    }

    func endFrame(startedAt ns: UInt64) {
        let (gen, active) = lock.withLock { () -> (UInt64, Bool) in
            inFlight = false
            let recent = lastFrameNs != 0 && ns > lastFrameNs && ns - lastFrameNs < 100_000_000
            lastFrameNs = ns
            return (generation, recent && !invalidated)
        }
        guard active else { return }
        for offsetMs: UInt64 in [5_500_000, 10_500_000] {
            let fireAt = ns &+ offsetMs
            let cutoff = ns &+ 12_500_000
            queue.asyncAfter(deadline: DispatchTime(uptimeNanoseconds: fireAt)) { [weak self] in
                self?.pulse(expectedGeneration: gen, cutoff: cutoff)
            }
        }
    }

    private func pulse(expectedGeneration: UInt64, cutoff: UInt64) {
        let ok = lock.withLock { !invalidated && !inFlight && generation == expectedGeneration }
        guard ok, DispatchTime.now().uptimeNanoseconds < cutoff else { return }
        tick += 1
        let sem = DispatchSemaphore(value: 0)
        let st = VTCompressionSessionEncodeFrame(session, imageBuffer: buffer,
            presentationTimeStamp: CMTime(value: tick, timescale: 240),
            duration: .invalid, frameProperties: nil, infoFlagsOut: nil) { _, _, _ in
            sem.signal()
        }
        if st == noErr { _ = sem.wait(timeout: .now() + 0.01) }
    }

    func invalidate() {
        let shouldInvalidate = lock.withLock { () -> Bool in
            guard !invalidated else { return false }
            invalidated = true
            generation &+= 1
            return true
        }
        if shouldInvalidate {
            queue.async { [session] in VTCompressionSessionInvalidate(session) }
        }
    }

    deinit { invalidate() }
}

// Submit frames and settings from one serial queue. VideoToolbox calls
// output in decode order on its own callback thread.
final class PictureEncoder {
    // A synchronous rejection and a callback may both report a failure.
    // Only the first result owns the submission.
    private final class Submission {
        var complete = false
    }

    let codec: PictureCodec
    var dropped: () -> Void = {}
    var submit = VTCompressionSessionEncodeFrame(_:imageBuffer:presentationTimeStamp:duration:frameProperties:infoFlagsOut:outputHandler:)
    private let session: VTCompressionSession
    private var keeper: EncoderKeepAwake?
    private let output: (EncodedPicture) -> Void
    private let fps: Int32
    private var bitrate: Int
    private var reduced = false
    private var tick: Int64 = 0
    private var previous: UInt32?
    private let state = NSLock()
    private var needsKey = true
    private let ltr: Bool
    private typealias Reference = (frame: UInt32, token: NSNumber)
    private var references = [Reference]()
    private var acknowledged: Reference?
    private var repairing: Reference?

    convenience init(width: Int, height: Int, bitrate: Int, fps: Int,
                     output: @escaping (EncodedPicture) -> Void) throws {
        try self.init(width: width, height: height, bitrate: bitrate, fps: fps,
                      longTermReferences: false, codec: .h264, keepAwake: false, output: output)
    }

    // LTR requires the drop-prone low-latency controller on M4.
    init(width: Int, height: Int, bitrate: Int, fps: Int, longTermReferences: Bool = false,
         codec: PictureCodec = .h264, keepAwake: Bool = false,
         output: @escaping (EncodedPicture) -> Void) throws {
        self.codec = codec
        ltr = longTermReferences
        self.output = output
        self.fps = Int32(fps)
        self.bitrate = bitrate
        var created: VTCompressionSession?
        let spec = [kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder: true,
                    kVTVideoEncoderSpecification_EnableLowLatencyRateControl: longTermReferences] as CFDictionary
        let codecType: CMVideoCodecType = codec == .hevc ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
        let status = VTCompressionSessionCreate(allocator: nil, width: Int32(width), height: Int32(height),
            codecType: codecType, encoderSpecification: spec,
            imageBufferAttributes: nil, compressedDataAllocator: nil, outputCallback: nil,
            refcon: nil, compressionSessionOut: &created)
        guard status == noErr, let created else { throw PictureError.videoToolbox(status) }
        session = created
        try set(kVTCompressionPropertyKey_RealTime, true)
        try set(kVTCompressionPropertyKey_AllowFrameReordering, false)
        if ltr {
            try set(kVTCompressionPropertyKey_EnableLTR, true)
        } else {
            try set(kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality, true)
        }
        if codec == .h264 {
            try set(kVTCompressionPropertyKey_ProfileLevel, kVTProfileLevel_H264_High_AutoLevel)
        }
        try set(kVTCompressionPropertyKey_ExpectedFrameRate, fps)
        _ = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaximumRealTimeFrameRate, value: 1000 as CFNumber)
        _ = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaximizePowerEfficiency, value: kCFBooleanFalse)
        try rate(bitrate)
        let ready = VTCompressionSessionPrepareToEncodeFrames(created)
        guard ready == noErr else { throw PictureError.videoToolbox(ready) }
        keeper = keepAwake ? EncoderKeepAwake() : nil
    }

    private func set(_ key: CFString, _ value: Any) throws {
        let status = VTSessionSetProperty(session, key: key, value: value as CFTypeRef)
        guard status == noErr else { throw PictureError.videoToolbox(status) }
    }

    private func rate(_ bps: Int) throws {
        try set(kVTCompressionPropertyKey_AverageBitRate, bps)
        if ltr { return }
        let bytes = Double(bps) / 8
        try set(kVTCompressionPropertyKey_DataRateLimits, [bytes, 1, bytes * 0.15, 0.1])
    }

    func setBitrate(_ bps: Int) {
        bitrate = bps
        changeRate(reduce: false)
    }

    private func changeRate(reduce: Bool) {
        do {
            try rate(reduce ? max(1, bitrate / 3) : bitrate)
            reduced = reduce
        } catch {
            fputs("encoder: rate change failed\n", stderr)
        }
    }

    // Feedback is cumulative. Only acknowledge the latest usable token so
    // the repair picture has a single, known dependency.
    func acknowledge(frame: UInt32) {
        state.withLock {
            guard let ref = references.last(where: { Int32(bitPattern: frame &- $0.frame) >= 0 }) else { return }
            if let old = acknowledged, Int32(bitPattern: ref.frame &- old.frame) <= 0 { return }
            acknowledged = ref
        }
    }

    func encode(_ surface: CVPixelBuffer, frame: UInt32, forceKey: Bool) {
        encode(surface, frame: frame, forceKey: forceKey, recover: false)
    }

    func encode(_ surface: CVPixelBuffer, frame: UInt32, forceKey: Bool, recover: Bool) {
        tick += 1
        let (request, reference) = state.withLock {
            defer { needsKey = false }
            let key = forceKey || needsKey || (recover && acknowledged == nil)
            // Pin the token if rate control defers this repair to a later input.
            if recover && !key && repairing == nil { repairing = acknowledged }
            return (key, repairing ?? acknowledged)
        }
        // A short cut on forced IDRs reduces serialization time on the link.
        // Restore the current target before submitting the next delta.
        let reduce = !ltr && request && tick > 1
        if reduce != reduced { changeRate(reduce: reduce) }
        var options = [CFString: Any]()
        if request {
            options[kVTEncodeFrameOptionKey_ForceKeyFrame] = true
        } else if let reference {
            options[kVTEncodeFrameOptionKey_AcknowledgedLTRTokens] = [reference.token]
            if recover { options[kVTEncodeFrameOptionKey_ForceLTRRefresh] = true }
        }
        let startedAt = DispatchTime.now().uptimeNanoseconds
        keeper?.beginFrame(at: startedAt)
        let submission = Submission()
        let completion: VTCompressionOutputHandler = { [self] status, flags, sample in
            let first = state.withLock {
                defer { submission.complete = true }
                return !submission.complete
            }
            guard first else { return }
            defer { keeper?.endFrame(startedAt: startedAt) }
            guard status == noErr, !flags.contains(.frameDropped), let sample else {
                if request || status != noErr { state.withLock { needsKey = true } }
                dropped()
                return
            }
            receive(sample, frame: frame, reference: reference?.frame)
        }
        var flags = VTEncodeInfoFlags()
        let status = submit(session, surface, CMTime(value: tick, timescale: fps), CMTime(value: 1, timescale: fps),
                            options.isEmpty ? nil : options as CFDictionary, &flags, completion)
        if status != noErr || flags.contains(.frameDropped) { completion(status, flags, nil) }
    }

    private func receive(_ sample: CMSampleBuffer, frame: UInt32, reference: UInt32?) {
        let info = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false)
            as? [[CFString: Any]])?.first
        let key = info?[kCMSampleAttachmentKey_NotSync] as? Bool != true
        // A refresh can land on a later callback if VT dropped its input.
        let refreshed = ltr && info?["ReferenceWasRefreshed" as CFString] as? Bool == true
        let dependency = refreshed ? reference : previous
        guard let data = try? PictureNAL.pack(sample, key: key, codec: codec), let base = key ? frame : dependency else {
            previous = nil
            state.withLock { needsKey = true }
            dropped()
            return
        }
        if ltr {
            state.withLock {
                if refreshed || key { repairing = nil }
                if key {
                    references.removeAll(keepingCapacity: true)
                    acknowledged = nil
                }
                if let token = info?[kVTSampleAttachmentKey_RequireLTRAcknowledgementToken] as? NSNumber {
                    references.append((frame, token))
                    if references.count > 40 { references.removeFirst() }
                }
            }
        }
        previous = frame
        output(EncodedPicture(frame: frame, base: base, key: key, annexB: data))
    }

    func invalidate() {
        keeper?.invalidate()
        VTCompressionSessionInvalidate(session)
    }

    deinit { invalidate() }
}
