package scheduler

// The blank import embeds the timezone database in the binary: schedule
// zones resolve from the process itself, never from the host operating
// system, so a deployment cannot silently lose a zone the stored rules
// depend on.
import _ "time/tzdata"
