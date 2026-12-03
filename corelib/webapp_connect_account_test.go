//go:build webapp

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

type fakePlaylists struct {
	fail    bool
	created []string
	deleted []string
}

var errLeaky = errors.New(`deezer gw playlist.create: https://www.deezer.com/ajax/gw-light.php?api_token=SECRET&arl=SECRET`)

func (f *fakePlaylists) CreatePrivatePlaylist(title, description string) (string, error) {
	if f.fail {
		return "", errLeaky
	}
	f.created = append(f.created, title+"|"+description)
	return "123", nil
}

func (f *fakePlaylists) PlaylistInfo(id string) (deezer.PlaylistMeta, error) {
	if f.fail {
		return deezer.PlaylistMeta{}, errLeaky
	}
	return deezer.PlaylistMeta{ID: id, OwnerID: "42", Private: true, Description: "d"}, nil
}

func (f *fakePlaylists) DeletePlaylist(id string) error {
	if f.fail {
		return errLeaky
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *fakePlaylists) Playlists() ([]deezer.Playlist, error) {
	if f.fail {
		return nil, errLeaky
	}
	return []deezer.Playlist{{ID: "1", Name: "OpenDeezer pairing (temporary)"}, {ID: "2", Name: "Road trip"}}, nil
}

// The adapter acts only as the node's user, on the client it was bound to,
// and never passes a Deezer error on.
func TestConnectAccountAdapter(t *testing.T) {
	f := &fakePlaylists{}
	signedIn := true
	a := connectAccount{uid: "42", c: f, same: func() bool { return signedIn }}
	ctx := context.Background()

	if _, err := a.CreateProof(ctx, "77", "t", "d"); err == nil {
		t.Fatal("wrote for another user id")
	}
	if id, err := a.CreateProof(ctx, "42", "t", "d"); err != nil || id != "123" {
		t.Fatalf("create: %q %v", id, err)
	}
	if rec, err := a.ReadProof(ctx, "123"); err != nil || rec.Owner != "42" || !rec.Private {
		t.Fatalf("read: %+v %v", rec, err)
	}
	if ids, err := a.ListProofs(ctx, "OpenDeezer pairing (temporary)"); err != nil || len(ids) != 1 || ids[0] != "1" {
		t.Fatalf("list: %v %v", ids, err)
	}
	if err := a.DeleteProof(ctx, "123"); err != nil || len(f.deleted) != 1 {
		t.Fatalf("delete: %v", err)
	}

	f.fail = true
	_, e1 := a.CreateProof(ctx, "42", "t", "d")
	_, e2 := a.ReadProof(ctx, "1")
	e3 := a.DeleteProof(ctx, "1")
	_, e4 := a.ListProofs(ctx, "t")
	for _, err := range []error{e1, e2, e3, e4} {
		if err == nil || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "token") {
			t.Fatalf("error passed on: %v", err)
		}
	}

	// The bound client is no longer that user's: nothing is done.
	signedIn = false
	f.fail = false
	if _, err := a.ReadProof(ctx, "1"); !errors.Is(err, errConnectAccount) {
		t.Fatalf("read as another user: %v", err)
	}
	if _, err := (connectAccount{uid: "42"}).ListProofs(ctx, "t"); !errors.Is(err, errConnectAccount) {
		t.Fatalf("no client: %v", err)
	}
}

type slowPlaylists struct {
	fakePlaylists
	release chan struct{}
}

func (s *slowPlaylists) DeletePlaylist(id string) error {
	<-s.release
	return nil
}

// A call returns when its context ends, even when Deezer does not answer.
func TestConnectAccountHonoursTheContext(t *testing.T) {
	s := &slowPlaylists{release: make(chan struct{})}
	defer close(s.release)
	a := connectAccount{uid: "42", c: s}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.DeleteProof(ctx, "1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the call did not return with its context")
	}
}

// After a sign-out the node's account still reaches the old user's client,
// so its playlists can be deleted when it stops.
func TestConnectAccountOutlivesTheSignOut(t *testing.T) {
	bind := connectAccountFor // the app's, before the test engine stubs it
	r := newResumeRig(t)
	webTestEngine(t)
	c := r.signIn("42")
	acct := bind("42").(connectAccount)
	if acct.c != c {
		t.Fatal("not bound to the signed-in client")
	}
	setTestClient(nil)
	if acct.c != c || !acct.same() {
		t.Fatal("the bound client was lost with the sign-out")
	}
}
