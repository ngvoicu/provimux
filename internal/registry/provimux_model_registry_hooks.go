package registry

// LookupClientModelInfo returns a private copy of this client's registered
// route, without falling back to another client or a static catalog. It is the
// whole entry behind LookupClientModelRoute.
func (r *ModelRegistry) LookupClientModelInfo(clientID string, modelIDs ...string) *ModelInfo {
	route := r.LookupClientModelRoute(clientID, modelIDs...)
	r.mutex.RLock()
	defer r.mutex.RUnlock()
	return CloneModelInfo(r.clientModelInfos[clientID][route.ID])
}
