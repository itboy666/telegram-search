package app

import "context"

// Can also run in an independent process. Both queues use database leases and
// shared bot gates, so additional workers cannot multiply the API rate budget.
func (a *App) RunChatMetadataMaintenance(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.RunBotTransientCleanup(ctx)
	}()
	a.RunChatMetadataRefresh(ctx)
	<-done
}
