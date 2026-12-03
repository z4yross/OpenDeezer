//go:build webapp

package main

import (
	"context"
	"errors"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// connectAccount is a Deezer session as Connect's automatic pairing sees it
// (connect.Account): a few playlist calls on the client that was signed in
// when the node started. It stays bound to that client, so that the node of
// a user who signed out or switched profile still deletes its pairing
// playlists in that user's account when it stops. Errors carry no detail
// (a gw error can quote a request URL, which holds the api token), and every
// call returns when its context ends.
type connectAccount struct {
	uid string
	c   connectPlaylists
	// same reports whether c is still signed in as uid.
	same func() bool
}

var _ connect.Account = connectAccount{}

var (
	errConnectAccount     = errors.New("connect: not signed in to that account")
	errConnectAccountCall = errors.New("connect: the Deezer call failed")
)

// connectPlaylists is the part of *deezer.Client automatic pairing uses.
type connectPlaylists interface {
	CreatePrivatePlaylist(title, description string) (string, error)
	PlaylistInfo(id string) (deezer.PlaylistMeta, error)
	DeletePlaylist(id string) error
	Playlists() ([]deezer.Playlist, error)
}

// connectAccountFor binds the account of a new node to the current client.
// A variable so tests can fake Deezer.
var connectAccountFor = func(uid string) connect.Account {
	c := curClient()
	if c == nil {
		return connectAccount{uid: uid}
	}
	return connectAccount{uid: uid, c: c, same: func() bool {
		resumeMu.Lock()
		defer resumeMu.Unlock()
		return resumeUserID(c) == uid
	}}
}

func (a connectAccount) client() (connectPlaylists, error) {
	if a.c == nil || (a.same != nil && !a.same()) {
		return nil, errConnectAccount
	}
	return a.c, nil
}

// connectCall runs f, returning early (f goes on, bounded by the HTTP
// client's own timeout) when ctx ends. Any error becomes a plain one.
func connectCall[T any](ctx context.Context, f func() (T, error)) (T, error) {
	var zero T
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return zero, errConnectAccountCall
		}
		return r.v, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (a connectAccount) CreateProof(ctx context.Context, uid, title, description string) (string, error) {
	if uid != a.uid {
		return "", errConnectAccount
	}
	c, err := a.client()
	if err != nil {
		return "", err
	}
	return connectCall(ctx, func() (string, error) { return c.CreatePrivatePlaylist(title, description) })
}

func (a connectAccount) ReadProof(ctx context.Context, ref string) (connect.ProofRecord, error) {
	c, err := a.client()
	if err != nil {
		return connect.ProofRecord{}, err
	}
	m, err := connectCall(ctx, func() (deezer.PlaylistMeta, error) { return c.PlaylistInfo(ref) })
	if err != nil {
		return connect.ProofRecord{}, err
	}
	return connect.ProofRecord{Owner: m.OwnerID, Private: m.Private, Description: m.Description}, nil
}

func (a connectAccount) DeleteProof(ctx context.Context, ref string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	_, err = connectCall(ctx, func() (struct{}, error) { return struct{}{}, c.DeletePlaylist(ref) })
	return err
}

func (a connectAccount) ListProofs(ctx context.Context, title string) ([]string, error) {
	c, err := a.client()
	if err != nil {
		return nil, err
	}
	ps, err := connectCall(ctx, c.Playlists)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ps {
		if p.Name == title {
			out = append(out, p.ID)
		}
	}
	return out, nil
}
