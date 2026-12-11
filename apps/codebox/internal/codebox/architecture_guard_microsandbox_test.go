//go:build !no_microsandbox

package codebox

import (
	"testing"

	msbplugin "github.com/etalab-ia/codebox/plugins/runtime/microsandbox"
)

// TestSharedMicrosandboxPinsMatchPluginConstants keeps the Microsandbox guest
// image pins exported for CI/build scripts in internal/codebox strictly
// synchronized with plugins/runtime/microsandbox.
func TestSharedMicrosandboxPinsMatchPluginConstants(t *testing.T) {
	if msbImage != msbplugin.DefaultGuestImage {
		t.Errorf("msbImage = %q, want microsandbox plugin DefaultGuestImage %q", msbImage, msbplugin.DefaultGuestImage)
	}
	if msbBrowserImage != msbplugin.DefaultBrowserImage {
		t.Errorf("msbBrowserImage = %q, want microsandbox plugin DefaultBrowserImage %q", msbBrowserImage, msbplugin.DefaultBrowserImage)
	}
	if msbBaseImage != msbplugin.UpstreamBaseImage {
		t.Errorf("msbBaseImage = %q, want microsandbox plugin UpstreamBaseImage %q", msbBaseImage, msbplugin.UpstreamBaseImage)
	}
	if msbBrowserBaseImage != msbplugin.UpstreamBrowserBaseImage {
		t.Errorf("msbBrowserBaseImage = %q, want microsandbox plugin UpstreamBrowserBaseImage %q", msbBrowserBaseImage, msbplugin.UpstreamBrowserBaseImage)
	}
}
