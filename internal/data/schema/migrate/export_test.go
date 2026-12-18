package migrate

import "io/fs"

// Load lets external integration tests append crash scenarios to a real chain.
func Load(files fs.FS) (Plan, error) { return load(files) }
