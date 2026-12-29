// Package work gives a task to an agent once. The hub keeps the ledger.
// The machine that starts the thread keeps a receipt in case its answer is lost.
package work

import "github.com/getlynk/lynk/internal/artifact/store"

// Work is one task, as commands and the page show it.
type Work = store.Work

// Told is the part "work" of the hub's look: newest first, at most 200.
type Told []Work
