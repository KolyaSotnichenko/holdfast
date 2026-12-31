// Те, що Go просить у macOS. Навпаки, shell.m викликає hfCall і hfClose з main_darwin.go.
#pragma once
#include <stdbool.h>

void hfRun(void);
char *hfBundleID(void);
void hfSetSharing(bool on);
int hfSecretLoad(void **data, int *size);
int hfSecretSave(const void *data, int size);
