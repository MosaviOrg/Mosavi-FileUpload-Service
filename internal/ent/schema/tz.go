package schema

// The schemas give created_at a fixed time zone. Embedding the time zone database makes time.LoadLocation independent
// of the host (minimal container images have no /usr/share/zoneinfo), so the lookup cannot fail at run time.
import _ "time/tzdata"
