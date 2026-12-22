// harness_server.go — Harness 次级独立端口服务的生命周期（harness.port > 0）。
//
// 默认 harness.port = 0 时不启动任何次级监听：/mcp + /api/harness/* 由
// 主服务 router 直接挂载（跟随 server.port 热切换——ServerManager.Restart
// 复用同一 handler）。port > 0 时额外启动一个仅挂载 /mcp + /api/harness/*
// 的轻量 http.Server（强制 127.0.0.1），接入端口冲突检测，并纳入
// App.Shutdown 的 500ms 优雅关闭。
package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/harness"
)

// startHarnessServer 在 127.0.0.1:<port> 启动次级 harness 服务。端口冲突
// 时走与主端口一致的 resolvePortConflict 协商（用户同意杀旧实例则重试）；
// 协商失败只禁用次级服务并告警——主服务不受影响（harness 是附加表面）。
func (a *App) startHarnessServer(port int) {
	if a.harnessService == nil {
		return
	}
	a.harnessMu.Lock()
	defer a.harnessMu.Unlock()
	// 幂等：已在监听同一端口则跳过。
	if a.harnessSrv != nil && a.harnessPortCur == port {
		return
	}
	a.stopHarnessServerLocked()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil && isAddrInUse(err) {
		if a.configDir != "" && resolvePortConflict(a.configDir, port) {
			ln, err = net.Listen("tcp", addr)
		}
	}
	if err != nil {
		a.logger.Warn("harness secondary server disabled: listen %s failed: %v", addr, err)
		return
	}
	srv := &http.Server{
		Handler:     a.harnessService.Handler(),
		ReadTimeout: time.Duration(a.cfg.Server.ReadTimeoutSec) * time.Second,
		IdleTimeout: time.Duration(a.cfg.Server.IdleTimeoutSec) * time.Second,
		// WriteTimeout 置 0：SSE 流式响应（invoke stream / MCP GET）由
		// handler 侧 context 超时控制（ResponseController 已豁免写 deadline），
		// 服务端写超时绝不腰斩长流。
		WriteTimeout:   0,
		MaxHeaderBytes: 1 << 20,
	}
	a.harnessSrv = srv
	a.harnessLn = ln
	a.harnessPortCur = port
	go func() {
		a.logger.Info("TinyLab harness (MCP + REST) listening on http://%s", addr)
		if serveErr := srv.Serve(ln); serveErr != nil && serveErr != http.ErrServerClosed {
			a.logger.Warn("harness server error: %v", serveErr)
		}
	}()
}

// stopHarnessServerLocked 停止次级服务（调用方必须持有 harnessMu）。
func (a *App) stopHarnessServerLocked() {
	if a.harnessSrv == nil {
		// 无服务可停也要保证端口状态归零（与 harnessSrv==nil 一致）。
		a.harnessPortCur = 0
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := a.harnessSrv.Shutdown(ctx); err != nil {
		a.logger.Warn("harness server graceful drain incomplete: %v", err)
	}
	_ = a.harnessSrv.Close()
	a.harnessSrv = nil
	a.harnessLn = nil
	// 端口状态归零：与 harnessSrv==nil 保持一致，applyHarnessConfig
	// 据此允许同端口热重试（监听失败后再次 PATCH 同值也能重新启动）。
	a.harnessPortCur = 0
}

// stopHarnessServer 是 stopHarnessServerLocked 的加锁入口。
func (a *App) stopHarnessServer() {
	a.harnessMu.Lock()
	defer a.harnessMu.Unlock()
	a.stopHarnessServerLocked()
}

// applyHarnessConfig 响应 settings PATCH：热更新运行配置并按需起停/重启
// 次级端口服务。主端口模式（port=0）下 harness 路由随主服务 handler
// 复用，无需任何动作。
func (a *App) applyHarnessConfig(hc config.HarnessConfig) {
	if a.harnessService == nil {
		return
	}
	if a.localEngineManager != nil {
		a.localEngineManager.SetReadOnly(hc.ReadOnly)
	}
	a.harnessService.SetRuntimeConfig(harness.RuntimeConfig{
		Token:            hc.Token,
		ReadOnly:         hc.ReadOnly,
		MaxInvokeBodyMB:  hc.MaxInvokeBodyMB,
		MaxConcurrency:   hc.MaxConcurrency,
		StreamTimeoutSec: hc.StreamTimeoutSec,
		Port:             hc.Port,
	})
	a.harnessMu.Lock()
	// 两种情况需要动作：端口值变化；或目标端口 >0 但次级服务未监听
	// （上次启动失败/已被关闭——允许热重试）。
	changed := a.harnessPortCur != hc.Port || (hc.Port > 0 && a.harnessSrv == nil)
	a.harnessMu.Unlock()
	if !changed {
		return
	}
	if hc.Port > 0 {
		a.startHarnessServer(hc.Port)
	} else {
		a.stopHarnessServer()
	}
}
