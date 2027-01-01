//go:build outrider_pause

package txn

import (
	"context"
	"os"
)

// 只编入测试用的程序：写入 OUTRIDER_PAUSE_AT 之前建立 OUTRIDER_PAUSED，然后一直等到收到终止信号或被强制结束。
func init() {
	beforeWrite = func(ctx context.Context, path string) {
		if path != os.Getenv("OUTRIDER_PAUSE_AT") {
			return
		}
		if err := os.WriteFile(os.Getenv("OUTRIDER_PAUSED"), nil, 0o600); err != nil {
			panic(err)
		}
		<-ctx.Done()
	}
}
