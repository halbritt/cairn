// Package swarmview holds the embedded page of the swarm view.
package swarmview

import "embed"

// FS holds the embedded presentation assets for the swarm view.
//
//go:embed index.html styles.css app.js plant.html plant.css plant.js needs.js line.js station.js capacity.js shift.js
var FS embed.FS
