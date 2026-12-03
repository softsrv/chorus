package web

import (
	"embed"
	"io/fs"
	"os"
)

//go:embed static
var embedded embed.FS

//go:embed app
var embeddedApp embed.FS

// AppAssetPaths are the router patterns (directories end in "/") that serve
// the family app's files at the site root. TestApp_AssetPathsCoverApp keeps
// it in step with web/app.
var AppAssetPaths = []string{"/css/", "/js/", "/fonts/", "/icon.svg"}

// Static returns the web test client's files (index.html, js, css), served
// under /dev/. Production serves the copy embedded in the binary; development
// reads from disk so edits to the client show up on reload without restarting
// the server.
func Static(fromDisk bool) fs.FS {
	return pick(embedded, "static", fromDisk)
}

// App returns the family web app's files (index.html, js, css, fonts), served
// at the site root. Like Static, development reads from disk and production
// serves the embedded copy.
func App(fromDisk bool) fs.FS {
	return pick(embeddedApp, "app", fromDisk)
}

func pick(embedded embed.FS, dir string, fromDisk bool) fs.FS {
	if fromDisk {
		if _, err := os.Stat("web/" + dir + "/index.html"); err == nil {
			return os.DirFS("web/" + dir)
		}
	}
	sub, err := fs.Sub(embedded, dir)
	if err != nil {
		panic(err) //nolint:forbidigo // The embed directives guarantee that each caller's directory exists.
	}
	return sub
}
