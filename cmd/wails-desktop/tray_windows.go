//go:build windows

package main

import (
	"context"
	"embed"

	"github.com/getlantern/systray"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed build/windows/icon.ico
var trayAssets embed.FS

func startTray(ctx context.Context) {
	go systray.Run(func() {
		icon, _ := trayAssets.ReadFile("build/windows/icon.ico")
		systray.SetIcon(icon)
		systray.SetTitle("Virtual LAN")
		systray.SetTooltip("Virtual LAN 联机大厅")
		show := systray.AddMenuItem("显示联机大厅", "打开 Virtual LAN 主窗口")
		systray.AddSeparator()
		quit := systray.AddMenuItem("退出 Virtual LAN", "断开网络并退出")
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-show.ClickedCh:
					wailsruntime.WindowShow(ctx)
					wailsruntime.WindowUnminimise(ctx)
				case <-quit.ClickedCh:
					wailsruntime.Quit(ctx)
					return
				}
			}
		}()
	}, func() {})
}

func stopTray() {
	systray.Quit()
}
