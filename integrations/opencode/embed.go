// Package opencode supplies the native adapter shipped with this Cairn binary.
package opencode

import _ "embed"

//go:embed cairn.ts
var adapter string

//go:embed messaging.ts
var messaging string

func Adapter() string { return adapter }

func MessagingAdapter() string { return adapter + "\n" + messaging }

//go:embed native-v2.ts
var nativePlugin string

func NativePlugin() string { return nativePlugin }

//go:embed recent-files.ts
var recentFiles string

func RecentFiles() string { return recentFiles }

//go:embed recent-files-v2.ts
var recentFilesPlugin string

func RecentFilesPlugin() string { return recentFilesPlugin }
