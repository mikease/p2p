package main

import (
	"embed"
	"fmt"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp()
	err := wails.Run(&options.App{
		Title:             "Virtual LAN",
		Width:             1280,
		Height:            800,
		MinWidth:          720,
		MinHeight:         560,
		Frameless:         true,
		HideWindowOnClose: false,
		CSSDragProperty:   "--wails-draggable",
		CSSDragValue:      "drag",
		AssetServer:       &assetserver.Options{Assets: assets},
		BackgroundColour:  &options.RGBA{R: 8, G: 17, B: 23, A: 1},
		OnStartup:         app.startup,
		OnShutdown:        app.shutdown,
		Bind:              app.Services(),
		Windows: &windows.Options{
			WebviewIsTransparent:              false,
			WindowIsTranslucent:               false,
			DisableWindowIcon:                 false,
			DisableFramelessWindowDecorations: false,
		},
	})
	if err != nil {
		fmt.Println("start Virtual LAN:", err)
	}
}
