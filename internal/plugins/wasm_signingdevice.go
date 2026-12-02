package plugins

import (
	"context"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/logging"
)

// SigningDevicePermission lets a plugin reach the till's hardware signing
// device through device_call (ADR-0225 Decision 2, ADR-0229 Decision 1). It
// names no host and grants no egress: PluginNetworkNeeds ignores it, so a
// holder is not "needs the network" for the known-offline short-circuit.
const SigningDevicePermission = "device:signing"

// signingDeviceName is the only device device_call knows.
const signingDeviceName = "signing"

// hostDeviceCall is device_call(device, request, dst, cap): the seam to the
// signingdevice service (design 1.1/1.2). Every refusal below returns
// hostErrDenied and the card is never reached:
//
//  1. the plugin holds device:signing (checked per call, a revoke bites at once);
//  2. the device name is "signing";
//  3. the plugin is the ACTIVE owner of the exclusive fiscal.sign.ask hook
//     (so only the one signing plugin ever speaks to the card);
//  4. the service is running and the shop's provider is the hardware one.
//
// Buffer ABI like the other host functions: min(len, cap) bytes are written,
// the full length returned. A card fault is an ANSWER ({"class":...}), not a
// host error. No PIN/PUK/export/initialise/lock operation exists behind it.
func hostDeviceCall(ctx context.Context, m api.Module, devPtr, devLen, reqPtr, reqLen, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	if code := brokerAllowed(ctx, s, "device_call", SigningDevicePermission); code != 0 {
		return code
	}
	dev, ok1 := readGuest(m, devPtr, devLen)
	req, ok2 := readGuest(m, reqPtr, reqLen)
	if !ok1 || !ok2 {
		return hostErrInvalid
	}
	if string(dev) != signingDeviceName {
		logging.L().Warnf("[wasm:%s] device_call: unknown device refused", s.pluginID)
		return hostErrDenied
	}
	owner, err := data.NewPluginRepo(s.db).HasActiveHook(ctx, s.pluginID, FiscalSignAskEvent)
	if err != nil {
		logging.L().Errorf("[wasm:%s] device_call: owner lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	if !owner {
		logging.L().Warnf("[wasm:%s] device_call refused: not the active fiscal.sign.ask owner", s.pluginID)
		return hostErrDenied
	}
	svc := signingdevice.Default()
	if !svc.Enabled(ctx) {
		return hostErrDenied
	}
	return writeGuest(m, dstPtr, dstCap, svc.Call(ctx, s.pluginID, req))
}
