//go:build ios

package clientkit

// On iOS the precise system version and hardware model come from the
// artemis_device_facts Swift plugin (UIDevice.systemVersion and utsname.machine);
// pure-Go sysctl values do not name iOS releases reliably.

func platformOSVersion() string { return "" }

func platformModel() string { return "" }
