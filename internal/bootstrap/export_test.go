package bootstrap

import "github.com/levapveeskela/lv24-brain/internal/ports"

// TakeawayStore exposes the takeaway store the runtime gave App to the
// external wiring test.
func (r *Runtime) TakeawayStore() ports.TakeawayStore { return r.takeaways }
