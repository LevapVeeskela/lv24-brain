package bootstrap

import (
	"context"
	"errors"

	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// connectionSources builds the read-only source of a configured connection
// (ports.SourceLookup). Building reads the connection's configuration only;
// nothing is fetched until the caller asks.
type connectionSources struct {
	connections ports.ConnectionStore
	registry    *connectorbuild.Registry
	deps        connectorbuild.Deps
}

func newConnectionSources(connections ports.ConnectionStore, secrets ports.SecretStore) connectionSources {
	return connectionSources{
		connections: connections,
		registry:    connectorbuild.Builtin(),
		deps:        connectorbuild.Deps{Credentials: connectorbuild.SecretCredentials{Store: secrets}, Secrets: secrets},
	}
}

// Source returns ok false for an unknown connection.
func (c connectionSources) Source(ctx context.Context, connectionID string) (ports.Source, bool, error) {
	connection, err := c.connections.Get(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	source, err := c.registry.Build(connection, c.deps)
	if err != nil {
		return nil, false, err
	}
	return source, true, nil
}

var _ ports.SourceLookup = connectionSources{}
