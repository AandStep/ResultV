package system

import (
	"net"
	"testing"
)

func TestInterfaceNetworkID_FallbackWithoutGetIfEntry2Ex(t *testing.T) {
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("net.Interfaces: %v", err)
	}

	var targetIndex int
	var expectedID string
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || VirtualInterfaceName(ifi.Name) {
			continue
		}
		if id := interfaceNetworkID(ifi.Index); id != "" {
			targetIndex = ifi.Index
			expectedID = id
			break
		}
	}

	oldEx := procGetIfEntry2Ex
	t.Cleanup(func() { procGetIfEntry2Ex = oldEx })
	procGetIfEntry2Ex = modNetmonIPHLPAPI.NewProc("GetIfEntry2ExDoesNotExist")

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked when GetIfEntry2Ex is missing: %v", r)
		}
	}()

	if targetIndex != 0 {
		got := interfaceNetworkID(targetIndex)
		if got != expectedID {
			t.Fatalf("fallback GetIfEntry2 returned %q, want %q", got, expectedID)
		}
	} else {
		_ = interfaceNetworkID(1)
	}
}

func TestInterfaceNetworkID_MissingBothProcsReturnsEmpty(t *testing.T) {
	oldEx := procGetIfEntry2Ex
	oldBase := procGetIfEntry2
	t.Cleanup(func() {
		procGetIfEntry2Ex = oldEx
		procGetIfEntry2 = oldBase
	})
	procGetIfEntry2Ex = modNetmonIPHLPAPI.NewProc("GetIfEntry2ExDoesNotExist")
	procGetIfEntry2 = modNetmonIPHLPAPI.NewProc("GetIfEntry2DoesNotExist")

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked when both procedures are missing: %v", r)
		}
	}()

	if got := interfaceNetworkID(1); got != "" {
		t.Fatalf("got %q, want empty string", got)
	}
}
