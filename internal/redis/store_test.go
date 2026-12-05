package redisstore

import "testing"

func TestKeyPreservesPodIdentity(t *testing.T) {
	t.Parallel()
	store := Store{context: "activescale:cluster-02"}
	const want = "activescale:cluster-02:api.v2.default:inbound_active_requests"
	if got := store.key("api.v2.default", "inbound_active_requests"); got != want {
		t.Errorf("Redis key = %q, want %q", got, want)
	}
}
