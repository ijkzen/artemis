//go:build android

package clientkit

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

// Pure-Go fallbacks for Android builds where the native plugin is unavailable.
// The artemis_device_facts Kotlin plugin is preferred because it reads
// android.os.Build and Settings.Global directly.

func platformOSVersion() string {
	return readAndroidSystemProperty("ro.build.version.release")
}

func platformModel() string {
	for _, key := range []string{"ro.product.marketname", "ro.vendor.oplus.market.name", "ro.config.marketing_name", "ro.product.model"} {
		if value := readAndroidSystemProperty(key); value != "" {
			return value
		}
	}
	return ""
}

func readAndroidSystemProperty(key string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/system/bin/getprop", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
