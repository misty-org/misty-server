package app

import (
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func (s *Server) mountMemoryRoutes(prefix string) {
	s.Router.Post(prefix+"/me/memory-facts", api.RememberFact(s.Database))
	s.Router.Get(prefix+"/me/memory-facts/{factID}", api.GetMemoryFact(s.Database))
	s.Router.Patch(prefix+"/me/memory-facts/{factID}", api.UpdateMemoryFact(s.Database))
	s.Router.Delete(prefix+"/me/memory-facts/{factID}", api.ForgetMemoryFact(s.Database))
	s.Router.Post(prefix+"/me/memory-facts/{factID}/restore", api.RestoreMemoryFact(s.Database))
	s.Router.Get(prefix+"/me/memory-events/{eventID}", api.GetMemoryEvent(s.Database))
	s.Router.Delete(prefix+"/me/memory-events/{eventID}", api.ForgetMemoryEvent(s.Database, true))
	s.Router.Post(prefix+"/me/memory-events/{eventID}/restore", api.ForgetMemoryEvent(s.Database, false))
	s.Router.Post(prefix+"/me/memory-recall", api.RecallMemory(s.Database))
	s.Router.Post(prefix+"/me/memory-brief", api.MemoryBrief(s.Database))
	s.Router.Get(prefix+"/me/memory-refresh", api.GetMemoryRefresh(s.Database))
	s.Router.Patch(prefix+"/me/memory-refresh", api.UpdateMemoryRefresh(s.Database, s.Realtime))
	s.Router.Post(prefix+"/me/memory-refresh/start", api.StartMemoryRefresh(s.Database))
	s.Router.Post(prefix+"/me/memory-refresh/changes", api.SaveMemoryChanges(s.Database))
	s.Router.Post(prefix+"/me/memory-refresh/finish", api.FinishMemoryRefresh(s.Database))
	s.Router.Post(prefix+"/me/memory-offers", api.OfferHowTo(s.Database))
	s.Router.Post(prefix+"/me/memory-offers/{offerID}/answer", api.AnswerMemoryOffer(s.Database))
	s.Router.Get(prefix+"/spaces/{spaceID}/memory-graph", api.MemoryGraph(s.Database))
}

// What agents may do on each page, and the runs that are held to it.
func (s *Server) mountRunRoutes(prefix string) {
	s.Router.Get(prefix+"/spaces/{spaceID}/permission-documents", api.PagePermits(s.Database))
	s.Router.Put(prefix+"/spaces/{spaceID}/permission-documents", api.SetMemoryPlace(s.Database))
	s.Router.Patch(prefix+"/spaces/{spaceID}/permission-documents/{page}", api.ChangePagePermit(s.Database))
	s.Router.Get(prefix+"/me/permission-documents", api.OwnPermits(s.Database))
	s.Router.Put(prefix+"/me/permission-documents/{page}", api.ChangeOwnPermit(s.Database))
	s.Router.Get(prefix+"/me/runs", api.ListRuns(s.Database))
	s.Router.Post(prefix+"/me/runs", api.StartRun(s.Database))
	s.Router.Get(prefix+"/me/runs/document", api.RunPagePermit(s.Database))
	s.Router.Get(prefix+"/me/runs/permit", api.RunPermit(s.Database))
	s.Router.Post(prefix+"/me/runs/check", api.CheckRun(s.Database))
	s.Router.Get(prefix+"/me/runs/{runID}", api.GetRun(s.Database))
	s.Router.Patch(prefix+"/me/runs/{runID}", api.UpdateRun(s.Database))
	s.Router.Post(prefix+"/me/runs/{runID}/narrow", api.NarrowRun(s.Database))
	s.Router.Post(prefix+"/me/runs/{runID}/pass", api.RenewRunPass(s.Database))
	s.Router.Post(prefix+"/me/runs/{runID}/stop", api.StopRun(s.Database))
}
