package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountSignInRoutes(prefix string) {
	s.Router.Post(prefix+"/auth/device", api.StartDeviceSignIn(s.Database))
	s.Router.Post(prefix+"/auth/second-factor", api.AnswerSecondFactor(s.Database))
	s.Router.Post(prefix+"/me/second-factor", s.liveSession(api.StartSecondFactor(s.Database)))
	s.Router.Post(prefix+"/me/second-factor/confirm", s.liveSession(api.ConfirmSecondFactor(s.Database)))
	s.Router.Delete(prefix+"/me/second-factor", s.liveSession(api.RemoveSecondFactor(s.Database)))
	s.Router.Post(prefix+"/me/second-factor/backup-codes", s.liveSession(api.RegenerateBackupCodes(s.Database)))
	s.Router.Get(prefix+"/auth/device/lookup", api.LookupDeviceSignIn(s.Database))
	s.Router.Post(prefix+"/auth/device/approve", s.liveSession(api.ApproveDeviceSignIn(s.Database)))
	s.Router.Post(prefix+"/auth/device/refuse", api.RefuseDeviceSignIn(s.Database))
	s.Router.Post(prefix+"/auth/device/pair", s.liveSession(api.StartDevicePairingOffer(s.Database)))
	s.Router.Get(prefix+"/auth/device/pair/{offerID}", s.liveSession(api.GetDevicePairingOffer(s.Database)))
	s.Router.Post(prefix+"/auth/device/pair/{offerID}/approve", s.liveSession(api.ApproveDevicePairingOffer(s.Database)))
	s.Router.Post(prefix+"/auth/device/pair/{offerID}/refuse", s.liveSession(api.RefuseDevicePairingOffer(s.Database)))
	s.Router.Get(prefix+"/auth/device/{deviceID}", api.WaitDeviceSignIn(s.Database))
	s.Router.Get(prefix+"/me/sessions", api.ListSessions(s.Database))
	s.Router.Delete(prefix+"/me/sessions/{sessionID}", api.SignOutSession(s.Database))
	s.Router.Post(prefix+"/me/sessions/sign-out-others", s.liveSession(api.SignOutOtherSessions(s.Database)))
	s.Router.Post(prefix+"/me/sessions/host", s.liveSession(api.StartHostSession(s.Database)))
	s.Router.Put(prefix+"/me/sessions/current/push", s.liveSession(api.SetPushTarget(s.Database)))
	s.Router.Get(prefix+"/me/sessions/current/push/key", s.liveSession(api.PushKey(s.Database)))
	s.Router.Delete(prefix+"/me/sessions/current/push", s.liveSession(api.RemovePushTargets(s.Database)))
	s.Router.Put(prefix+"/me/sessions/current/push/filter", s.liveSession(api.SetPushFilter(s.Database)))
	s.Router.Put(prefix+"/me/sessions/current/push/seen", s.liveSession(api.SeePush(s.Database)))
	s.Router.Post(prefix+"/rooms/tickets", s.liveSession(api.RoomTicket(s.Database)))
	s.Router.Get(prefix+"/me/devices", api.ListDevices(s.Database, s.Realtime))
	s.Router.Delete(prefix+"/me/devices/{deviceID}", api.RemoveDevice(s.Database, s.Realtime))
	s.Router.Post(prefix+"/me/devices/{deviceID}/revoke", api.RemoveDevice(s.Database, s.Realtime))
	s.Router.Put(prefix+"/me/devices/{deviceID}/capabilities", api.UpdateAccountDeviceCapabilities(s.Database))
	s.Router.Put(prefix+"/me/devices/{deviceID}/main", api.MakeMainDevice(s.Database, s.Realtime))
	s.Router.Patch(prefix+"/me/devices/{deviceID}", api.RenameDevice(s.Database))
}
