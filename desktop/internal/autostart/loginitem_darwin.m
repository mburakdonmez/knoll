#import <AppKit/AppKit.h>
#import <Foundation/Foundation.h>
#import <ServiceManagement/ServiceManagement.h>
#include <stdlib.h>
#include <string.h>
#include "loginitem_darwin.h"

extern void knollLaunchFinished(bool loginItem);

int knollLoginItemStatus(void) {
	if (@available(macOS 13.0, *)) {
		return (int)[SMAppService mainAppService].status;
	}
	return -1;
}

static char *errorText(NSError *err, const char *fallback) {
	NSString *s = err != nil ? [err localizedDescription] : nil;
	return strdup(s != nil ? [s UTF8String] : fallback);
}

char *knollLoginItemRegister(void) {
	if (@available(macOS 13.0, *)) {
		NSError *err = nil;
		if ([[SMAppService mainAppService] registerAndReturnError:&err]) {
			return NULL;
		}
		return errorText(err, "register failed");
	}
	return strdup("Login Items need macOS 13");
}

char *knollLoginItemUnregister(void) {
	if (@available(macOS 13.0, *)) {
		NSError *err = nil;
		if ([[SMAppService mainAppService] unregisterAndReturnError:&err]) {
			return NULL;
		}
		return errorText(err, "unregister failed");
	}
	return strdup("Login Items need macOS 13");
}

void knollLoginItemOpenSettings(void) {
	if (@available(macOS 13.0, *)) {
		[SMAppService openSystemSettingsLoginItems];
	}
}

// SMAppService starts the app with no arguments. The first Apple event tells a login launch apart.
void knollWatchLaunch(void) {
	[[NSNotificationCenter defaultCenter] addObserverForName:NSApplicationDidFinishLaunchingNotification
	                                                  object:nil
	                                                   queue:nil
	                                              usingBlock:^(NSNotification *note) {
		NSAppleEventDescriptor *ev = [[NSAppleEventManager sharedAppleEventManager] currentAppleEvent];
		bool login = ev != nil && [ev eventID] == kAEOpenApplication &&
		             [[ev paramDescriptorForKeyword:keyAEPropData] enumCodeValue] == keyAELaunchedAsLogInItem;
		knollLaunchFinished(login);
	}];
}
