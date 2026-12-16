#ifndef KNOLL_LOGINITEM_DARWIN_H
#define KNOLL_LOGINITEM_DARWIN_H

#include <stdbool.h>

// SMAppService.mainApp status (0-3), or -1 before macOS 13.
int knollLoginItemStatus(void);
// The error message (free it), or NULL.
char *knollLoginItemRegister(void);
char *knollLoginItemUnregister(void);
void knollLoginItemOpenSettings(void);
// Calls knollLaunchFinished once the app finished launching.
void knollWatchLaunch(void);

#endif
