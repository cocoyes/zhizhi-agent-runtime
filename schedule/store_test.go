package schedule_test

import (
	"github.com/cocoyes/zhizhi-agent-runtime/schedule"
	"github.com/cocoyes/zhizhi-agent-runtime/schedule/storetest"
	"testing"
)

func TestMemoryStoreContract(t *testing.T) {
	storetest.Run(t, func() schedule.Store { return schedule.NewMemoryStore() })
	storetest.RunEvents(t, func() schedule.EventStore { return schedule.NewMemoryStore() })
}
