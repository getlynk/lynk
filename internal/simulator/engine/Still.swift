import Foundation
import ImageIO
import VideoToolbox

// One small upright picture as JPEG, for the list on the page.
func still(_ display: Display) throws -> Data {
    guard let surface = display.surface else { throw EngineError.display }
    var turner = Turner()
    var image: CGImage?
    VTCreateCGImageFromCVPixelBuffer(try turner.turn(wrap(surface), display.place.turns), options: nil, imageOut: &image)
    let data = NSMutableData()
    guard let image, let file = CGImageDestinationCreateWithData(data, "public.jpeg" as CFString, 1, nil) else { throw EngineError.buffer }
    let options: [CFString: Any] = [kCGImageDestinationImageMaxPixelSize: 720, kCGImageDestinationLossyCompressionQuality: 0.7]
    CGImageDestinationAddImage(file, image, options as CFDictionary)
    guard CGImageDestinationFinalize(file) else { throw EngineError.encoder }
    return data as Data
}
