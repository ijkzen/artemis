//go:build darwin && !ios

package clientui

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

var textRenderOnce sync.Once

// UseZCodeTextRendering selects Core Text's unthickened glyph rasterization,
// matching Chromium's -webkit-font-smoothing: antialiased on macOS. The
// process-local argument domain leaves the user's persistent defaults alone.
func UseZCodeTextRendering() {
	textRenderOnce.Do(func() {
		_, _ = purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	})
	defaults := objc.ID(objc.GetClass("NSUserDefaults")).Send(objc.RegisterName("standardUserDefaults"))
	zero := objc.ID(objc.GetClass("NSNumber")).Send(objc.RegisterName("numberWithInteger:"), 0)
	key := textRenderNSString("AppleFontSmoothing")
	domainValues := objc.ID(objc.GetClass("NSDictionary")).Send(objc.RegisterName("dictionaryWithObject:forKey:"), zero, key)
	defaults.Send(objc.RegisterName("setVolatileDomain:forName:"), domainValues, textRenderNSString("NSArgumentDomain"))
}

func textRenderNSString(value string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), value)
}
