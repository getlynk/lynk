// UniversalHID report adapted from serve-sim. See NOTICE.md.
// swiftcall places the receiver and typed error flag in the Swift ABI registers.
#include "Digitizer.h"
#include <mach/mach_time.h>
#include <ptrauth.h>
#include <stddef.h>

#define SWIFT(name) __asm__("_$s" name) __attribute__((swiftcall))
#define SELF void * __attribute__((swift_context))
typedef struct { uint64_t lo, hi; } Data;
typedef struct { void *metadata; uintptr_t state; } Metadata;

extern char reportType[] __asm__("_$s12UniversalHID15DigitizerReportVN");
extern char contactType[] __asm__("_$s12UniversalHID16DigitizerContactVN");
extern char descriptor[] __asm__("_$s12UniversalHID15DigitizerReportVAA05EventD18DescriptorProtocolAAWP");
extern char protocol[] __asm__("_$s12UniversalHID15DigitizerReportVAA05EventD8ProtocolAAWP");
extern void makeReport(void * __attribute__((swift_indirect_result)), void *, void *, void *)
    SWIFT("12UniversalHID19EventReportProtocolPA2A0cd10DescriptorE0RzrlExycfC");
extern Data makeContact(void) SWIFT("12UniversalHID16DigitizerContactVACycfC");
extern void setIndex(intptr_t, SELF) SWIFT("12UniversalHID16DigitizerContactV5indexSivs");
extern void setX(double, SELF) SWIFT("12UniversalHID16DigitizerContactV1xSdvs");
extern void setY(double, SELF) SWIFT("12UniversalHID16DigitizerContactV1ySdvs");
extern void setTouch(bool, SELF) SWIFT("12UniversalHID16DigitizerContactV5touchSbvs");
extern void setRange(bool, SELF) SWIFT("12UniversalHID16DigitizerContactV5rangeSbvs");
extern void setCount(uint8_t, SELF) SWIFT("12UniversalHID15DigitizerReportV12contactCounts5UInt8Vvs");
extern void setContact(Data, intptr_t, SELF) SWIFT("12UniversalHID15DigitizerReportV10setContact_7atIndexyAA0cF0V_SitF");
extern void setIdentity(uint8_t, intptr_t, SELF) SWIFT("12UniversalHID15DigitizerReportV18setContactIdentity_7atIndexys5UInt8V_SitF");
extern void setTime(uint64_t, bool, SELF) SWIFT("12UniversalHID15DigitizerReportV15remoteTimestamps6UInt64VSgvs");
extern Metadata errorType(uintptr_t) SWIFT("10CoreDevice0aB5ErrorVMa");
extern void sendReport(Data, void *, void *, void *, void *, SELF, void ** __attribute__((swift_error_result)))
    SWIFT("10CoreDevice19UniversalHIDServiceP4send6report2toy0C3HID9HIDReportV_AA0D2IDVtAA0aB5ErrorVYKFTj");

static void **witnesses(void *type) {
    return ptrauth_strip(((void **)type)[-1], ptrauth_key_process_independent_data);
}

static void destroy(void *value, void *type) {
    typedef void (*Destroy)(void *, void *) __attribute__((swiftcall));
    ((Destroy)ptrauth_strip(witnesses(type)[1], ptrauth_key_function_pointer))(value, type);
}

bool sendDigitizer(void *service, uint32_t panel, const Contact *contacts, int count) {
    if ((size_t)witnesses(contactType)[8] != sizeof(Data) ||
        (size_t)witnesses(reportType)[8] != sizeof(Data)) return false;
    Data report;
    makeReport(&report, reportType, descriptor, protocol);
    setCount(count, &report);
    for (int i = 0; i < count; i++) {
        Data contact = makeContact();
        setIndex(i + 1, &contact);
        setX(contacts[i].x, &contact);
        setY(contacts[i].y, &contact);
        setTouch(contacts[i].down, &contact);
        setRange(contacts[i].down, &contact);
        setContact(contact, i, &report);
        destroy(&contact, contactType);
        setIdentity(i + 1, i, &report);
    }
    void *error = errorType(0).metadata, *failed = NULL;
    _Alignas(16) uint8_t storage[(size_t)witnesses(error)[8]];
    uint64_t target = panel;
    void **box = service;
    setTime(mach_absolute_time(), false, &report);
    sendReport(report, &target, storage, box[3], box[4], service, &failed);
    destroy(&report, reportType);
    if (failed) destroy(storage, error);
    return !failed;
}
