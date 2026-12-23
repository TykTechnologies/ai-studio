package secret

// System is the operating system's store, nil when there is none.
func System() Store { return NewKeychain("/usr/bin/security") }
