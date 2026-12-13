// Package swarmview holds the embedded page of the swarm view.
package swarmview

import "embed"

// FS holds the embedded presentation assets for the swarm view.
//
//go:embed plant.html plant.css plant.js memories.html memories.js memories.css needs.js line.js station.js capacity.js shift.js directory.js
var FS embed.FS
