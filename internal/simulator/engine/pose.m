// Folds or turns the simulator it runs in, or takes it home, one pose a line: echo open | xcrun simctl spawn <UDID> pose
// It stays for as long as somebody watches, because starting it takes long on a busy Mac.
// The two HID controls are adapted from agent-device. Only a Duo has the one that turns it, so others get the message
// of Apple's Simulator, adapted from serve-sim. See NOTICE.md.
#import <Foundation/Foundation.h>
#import <mach/mach.h>
#import <mach/mach_time.h>

extern CFDataRef IOCFSerialize(CFTypeRef object, CFOptionFlags options);
extern CFTypeRef IOHIDEventCreateVendorDefinedEvent(CFAllocatorRef allocator, uint64_t timestamp,
    uint32_t page, uint32_t usage, uint32_t version, const uint8_t *data, CFIndex length, uint32_t options);
extern CFTypeRef IOHIDEventCreateKeyboardEvent(CFAllocatorRef allocator, uint64_t timestamp,
    uint32_t page, uint32_t usage, Boolean down, uint32_t options);
extern CFTypeRef IOHIDEventSystemClientCreate(CFAllocatorRef allocator);
extern void IOHIDEventSystemClientDispatchEvent(CFTypeRef client, CFTypeRef event);

extern kern_return_t bootstrap_look_up(mach_port_t bootstrap, const char *name, mach_port_t *port);

static CFTypeRef client;
static bool folds;

static void send(CFTypeRef event) {
    if (!event) return;
    IOHIDEventSystemClientDispatchEvent(client, event);
    CFRelease(event);
}

static void turn(uint32_t orientation) {
    union { mach_msg_header_t head; uint32_t words[28]; } message = {0};
    if (bootstrap_look_up(bootstrap_port, "PurpleWorkspacePort", &message.head.msgh_remote_port)) return;
    message.head.msgh_bits = MACH_MSGH_BITS(MACH_MSG_TYPE_MOVE_SEND, 0);
    message.head.msgh_size = 108;
    message.head.msgh_id = 0x7b;
    message.words[6] = 50 | 0x20000; // the device was turned, says the host
    message.words[18] = sizeof orientation;
    message.words[19] = orientation;
    if (mach_msg_send(&message.head)) mach_msg_destroy(&message.head);
}

static void take(NSString *pose) {
    @autoreleasepool {
        if ([pose isEqualToString:@"home"]) {
            send(IOHIDEventCreateKeyboardEvent(NULL, mach_absolute_time(), 0x0c, 0x40, true, 0));
            usleep(80000);
            send(IOHIDEventCreateKeyboardEvent(NULL, mach_absolute_time(), 0x0c, 0x40, false, 0));
            return;
        }
        NSNumber *angle = @{@"closed": @0, @"open": @180}[pose];
        if (!angle && ![@[@"portrait", @"landscape-left"] containsObject:pose]) return;
        if (!angle && !folds) return turn([pose isEqualToString:@"portrait"] ? 1 : 4);
        NSDictionary *control = @{
            @"provider": @"com.apple.Virtualization.VirtualMachines",
            @"source": angle ? @"hinge-slider-control" : @"orientation-picker-control",
            @"type": angle ? @"range" : @"enum",
            @"value": angle ?: pose,
        };
        NSData *data = CFBridgingRelease(IOCFSerialize((__bridge CFTypeRef)control, 1));
        if (data) send(IOHIDEventCreateVendorDefinedEvent(NULL, mach_absolute_time(), 0xff61, 0x5b, 0, data.bytes, data.length, 0));
    }
}

int main(int count, char **words) {
    folds = count > 1 && !strcmp(words[1], "folds");
    if (!(client = IOHIDEventSystemClientCreate(NULL))) return 1;
    char line[32];
    while (fgets(line, sizeof line, stdin)) {
        line[strcspn(line, "\n")] = 0;
        take(@(line));
    }
    return 0;
}
