#include <stdbool.h>
#include <stdint.h>
typedef struct { double x, y; bool down; } Contact;
bool sendDigitizer(void *service, uint32_t panel, const Contact *contacts, int count);
