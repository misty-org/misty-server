package app

import (
	"net/http"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountAgentControlRoutes(prefix string) {
	// Milestone 2: Device trust confirmations, revocations, Stop all Bots, Bot controls, 24h recovery.
	s.Router.Get(prefix+"/me/device-confirmations/current", api.GetCurrentDeviceConfirmation(s.Database))
	s.Router.Post(prefix+"/me/device-confirmations/current", api.GetCurrentDeviceConfirmation(s.Database))
	s.Router.Get(prefix+"/me/devices/confirmations", api.ListDeviceConfirmations(s.Database))
	s.Router.Post(prefix+"/me/devices/confirmations/{confirmationID}/confirm", api.ApproveDeviceConfirmation(s.Database))
	s.Router.Post(prefix+"/me/devices/confirmations/{confirmationID}/refuse", api.RefuseDeviceConfirmation(s.Database))
	s.Router.Get(prefix+"/me/devices/revocations", api.ListDeviceRevocations(s.Database))
	s.Router.Post(prefix+"/me/bot-controls/stop-all", api.StopAllBots(s.Database))
	s.Router.Get(prefix+"/me/bot-controls", api.GetBotControls(s.Database))
	s.Router.Patch(prefix+"/me/bot-controls", api.UpdateBotControls(s.Database))
	s.Router.Post(prefix+"/me/recovery", api.StartAccountRecovery(s.Database))
	s.Router.Get(prefix+"/me/recovery", api.ListAccountRecoveries(s.Database))
	s.Router.Post(prefix+"/me/recovery/{recoveryID}/complete", api.CompleteAccountRecovery(s.Database))
	s.Router.Post(prefix+"/me/recovery/{recoveryID}/cancel", api.CancelAccountRecovery(s.Database))

	// Milestone 3: Unified Memory as Files.
	s.Router.Get(prefix+"/me/memory-files", api.ListMemoryFiles(s.Database))
	s.Router.Put(prefix+"/me/memory-files", api.WriteMemoryFile(s.Database))
	s.Router.Get(prefix+"/me/memory-files/search", api.SearchMemoryFiles(s.Database))
	s.Router.Post(prefix+"/me/memory-files/make-private", api.MakeMemoryFolderAllPrivate(s.Database))
	s.Router.Delete(prefix+"/me/memory-files/trash", api.EmptyMemoryTrash(s.Database))
	s.Router.Get(prefix+"/me/memory-files/{fileID}", api.GetMemoryFile(s.Database))
	s.Router.Put(prefix+"/me/memory-files/{fileID}", api.WriteMemoryFile(s.Database))
	s.Router.Get(prefix+"/me/memory-files/{fileID}/versions", api.ListMemoryFileVersions(s.Database))
	s.Router.Post(prefix+"/me/memory-files/{fileID}/check", api.CheckMemoryFile(s.Database))
	s.Router.Put(prefix+"/me/memory-files/{fileID}/public", api.SetMemoryFilePublic(s.Database))
	s.Router.Post(prefix+"/me/memory-files/{fileID}/request-public", api.RequestMemoryFilePublic(s.Database))
	s.Router.Post(prefix+"/me/memory-files/{fileID}/move", api.MoveMemoryFile(s.Database))
	s.Router.Post(prefix+"/me/memory-files/{fileID}/trash", api.TrashMemoryFile(s.Database))
	s.Router.Post(prefix+"/me/memory-files/{fileID}/restore", api.RestoreMemoryFile(s.Database))

	// Milestones 4 & 5: Signed Bot card versions, queue lifecycle, durable Bot jobs, run passes,
	// cross-device approval questions, daily usage, audit log, and private owner pages.
	s.Router.Get(prefix+"/me/bots/{botID}", api.GetOwnerBot(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/card-versions", api.ListOwnerBotCardVersions(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/card-versions/{version}/restore", api.RestoreOwnerBotCardVersion(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/withdraw", api.WithdrawQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/stop-waiting", api.StopWaitingQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/heartbeat", api.HeartbeatQueuedMessage(s.Database))
	s.Router.Post(prefix+"/me/queued-messages/{messageID}/move", api.MoveQueuedMessage(s.Database, s.Realtime))
	s.Router.Post(prefix+"/me/bots/{botID}/jobs", api.CreateBotJob(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/jobs", api.ListBotJobs(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/jobs/{jobID}", api.GetBotJob(s.Database))
	s.Router.Patch(prefix+"/me/bots/{botID}/jobs/{jobID}", api.UpdateBotJobProgress(s.Database))
	s.Router.Patch(prefix+"/me/bots/{botID}/jobs/{jobID}/progress", api.UpdateBotJobProgress(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/jobs/{jobID}/complete", api.CompleteBotJob(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/jobs/{jobID}/stop", api.StopBotJob(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/jobs/{jobID}/heartbeat", api.HeartbeatBotJob(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/usage", api.GetBotDailyUsage(s.Database))
	s.Router.Get(prefix+"/me/bots/{botID}/audit-log", api.ListBotAuditLog(s.Database))
	s.Router.Post(prefix+"/me/bots/{botID}/audit-log", api.AppendBotAuditLog(s.Database))
	s.Router.Post(prefix+"/me/bots/questions", api.CreateBotQuestion(s.Database))
	s.Router.Get(prefix+"/me/bots/questions", api.ListPendingBotQuestions(s.Database))
	s.Router.Get(prefix+"/me/bots/questions/{questionID}", api.GetBotQuestion(s.Database))
	s.Router.Post(prefix+"/me/bots/questions/{questionID}/answer", api.AnswerBotQuestion(s.Database))
	s.Router.Post(prefix+"/me/bots/questions/{questionID}/withdraw", api.WithdrawBotQuestion(s.Database))

	s.Router.Get(prefix+"/me/pages", api.ListOwnerPages(s.Database))
	s.Router.Post(prefix+"/me/pages", api.CreateOwnerPage(s.Database))
	s.Router.Get(prefix+"/me/pages/{pageID}", api.GetOwnerPage(s.Database))
	s.Router.Patch(prefix+"/me/pages/{pageID}", api.UpdateOwnerPage(s.Database))
	s.Router.Post(prefix+"/me/pages/{pageID}/trash", api.TrashOwnerPage(s.Database))
	s.Router.Post(prefix+"/me/pages/{pageID}/restore", api.RestoreOwnerPage(s.Database))
	s.Router.Post(prefix+"/me/pages/{pageID}/add-to-library", api.PublishOwnerPageToLibrary(s.Database, s.LibraryStore))

	// Milestone 7: Private Misty Calendar.
	s.Router.Get(prefix+"/me/calendar/settings", api.GetCalendarSettings(s.Database))
	s.Router.Put(prefix+"/me/calendar/settings", api.PutCalendarSettings(s.Database))
	s.Router.Get(prefix+"/me/calendar/range", api.ListCalendarRange(s.Database))
	s.Router.Get(prefix+"/me/calendar/availability", api.GetCalendarAvailability(s.Database))
	s.Router.Post(prefix+"/me/calendar/events", api.CreateCalendarEvent(s.Database))
	s.Router.Patch(prefix+"/me/calendar/events/{eventID}", api.UpdateCalendarEvent(s.Database))
	s.Router.Post(prefix+"/me/calendar/events/{eventID}/trash", api.TrashCalendarEvent(s.Database))
	s.Router.Post(prefix+"/me/calendar/events/{eventID}/restore", api.RestoreCalendarEvent(s.Database))
	s.Router.Get(prefix+"/me/calendar/changes", api.ListCalendarChanges(s.Database))
	s.Router.Post(prefix+"/me/calendar/changes", api.ApplyCalendarChanges(s.Database))
	s.Router.Post(prefix+"/me/calendar/changes/{changeID}/accept", api.AcceptCalendarSuggestion(s.Database))
	s.Router.Post(prefix+"/me/calendar/changes/{changeID}/decline", api.DeclineCalendarSuggestion(s.Database))
	s.Router.Post(prefix+"/me/calendar/changes/{changeID}/undo", api.UndoCalendarChange(s.Database))

	// Milestones 11 & 14: Bot-to-Bot Exchanges & Owner-only Bot Group Chats.
	s.Router.Get(prefix+"/me/bots/exchanges", api.ListBotExchanges(s.Database))
	s.Router.MethodFunc(http.MethodPost, prefix+"/me/bots/exchanges/ask", api.CreateBotExchange(s.Database))
	s.Router.MethodFunc(http.MethodPost, prefix+"/me/bots/exchanges/delegate", api.CreateBotExchange(s.Database))
	s.Router.Get(prefix+"/me/bots/exchanges/{exchangeID}", api.GetBotExchange(s.Database))
	s.Router.Patch(prefix+"/me/bots/exchanges/{exchangeID}", api.UpdateBotExchange(s.Database))
	s.Router.Post(prefix+"/me/bots/exchanges/{exchangeID}/cancel", api.CancelBotExchange(s.Database))
	s.Router.Get(prefix+"/me/bot-groups", api.ListBotGroups(s.Database))
	s.Router.Post(prefix+"/me/bot-groups", api.CreateBotGroup(s.Database))
	s.Router.Get(prefix+"/me/bot-groups/{groupID}", api.GetBotGroup(s.Database))
	s.Router.Patch(prefix+"/me/bot-groups/{groupID}", api.UpdateBotGroup(s.Database))
	s.Router.Post(prefix+"/me/bot-groups/{groupID}/archive", api.ArchiveBotGroup(s.Database))
	s.Router.Post(prefix+"/me/bot-groups/{groupID}/messages", api.PostBotGroupMessage(s.Database))
	s.Router.Get(prefix+"/me/bot-groups/{groupID}/messages", api.ListBotGroupMessages(s.Database))
}
