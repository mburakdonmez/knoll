package secrets

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

const (
	ssDest       = "org.freedesktop.secrets"
	ssPath       = dbus.ObjectPath("/org/freedesktop/secrets")
	ssService    = "org.freedesktop.Secret.Service"
	ssCollection = "org.freedesktop.Secret.Collection"
	ssItem       = "org.freedesktop.Secret.Item"
	ssSession    = "org.freedesktop.Secret.Session"
	ssNoPrompt   = dbus.ObjectPath("/")
)

var errKeyringLocked = errors.New("the keyring is locked; unlock it in the desktop session")

// secretServiceStore keeps the ring in the default collection of the
// freedesktop Secret Service (GNOME Keyring, KWallet) on the session bus.
// It uses a plain session: the bus is local to the user.
type secretServiceStore struct {
	item string
}

// ssSecret is the Secret struct (oayays) of the Secret Service API.
type ssSecret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

func (s *secretServiceStore) Kind() string { return KindSecretService }

func (s *secretServiceStore) Describe() string {
	return "the default keyring of the Secret Service (item " + s.item + ")"
}

func (s *secretServiceStore) location() string { return "secret-service:" + s.item }

func (s *secretServiceStore) attrs() map[string]string {
	return map[string]string{"application": "knoll", "item": s.item}
}

// ssConn is one connection with an open plain session and the unlocked default collection.
type ssConn struct {
	conn       *dbus.Conn
	session    dbus.ObjectPath
	collection dbus.BusObject
}

func (s *secretServiceStore) connect(ctx context.Context) (*ssConn, error) {
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("no D-Bus session bus for the Secret Service (it needs a desktop session; choose systemd-creds or file): %w", err)
	}
	c := &ssConn{conn: conn}
	svc := conn.Object(ssDest, ssPath)
	var out dbus.Variant
	if err := svc.CallWithContext(ctx, ssService+".OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&out, &c.session); err != nil {
		conn.Close()
		return nil, fmt.Errorf("open a Secret Service session: %w", err)
	}
	var coll dbus.ObjectPath
	if err := svc.CallWithContext(ctx, ssService+".ReadAlias", 0, "default").Store(&coll); err != nil {
		c.close(ctx)
		return nil, fmt.Errorf("find the default keyring: %w", err)
	}
	if coll == ssNoPrompt {
		c.close(ctx)
		return nil, errors.New("the Secret Service has no default keyring")
	}
	if err := c.unlock(ctx, coll); err != nil {
		c.close(ctx)
		return nil, err
	}
	c.collection = conn.Object(ssDest, coll)
	return c, nil
}

func (c *ssConn) unlock(ctx context.Context, paths ...dbus.ObjectPath) error {
	var unlocked []dbus.ObjectPath
	var prompt dbus.ObjectPath
	svc := c.conn.Object(ssDest, ssPath)
	if err := svc.CallWithContext(ctx, ssService+".Unlock", 0, paths).Store(&unlocked, &prompt); err != nil {
		return fmt.Errorf("unlock the keyring: %w", err)
	}
	if prompt != ssNoPrompt {
		return errKeyringLocked
	}
	return nil
}

func (c *ssConn) close(ctx context.Context) {
	if c.session != "" {
		c.conn.Object(ssDest, c.session).CallWithContext(ctx, ssSession+".Close", 0)
	}
	c.conn.Close()
}

func (c *ssConn) search(ctx context.Context, attrs map[string]string) ([]dbus.ObjectPath, error) {
	var items []dbus.ObjectPath
	if err := c.collection.CallWithContext(ctx, ssCollection+".SearchItems", 0, attrs).Store(&items); err != nil {
		return nil, fmt.Errorf("search the keyring: %w", err)
	}
	return items, nil
}

func (s *secretServiceStore) Load(ctx context.Context) ([]byte, error) {
	c, err := s.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer c.close(ctx)
	items, err := c.search(ctx, s.attrs())
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, ErrNoKey
	}
	if err := c.unlock(ctx, items[0]); err != nil {
		return nil, err
	}
	var sec ssSecret
	if err := c.conn.Object(ssDest, items[0]).CallWithContext(ctx, ssItem+".GetSecret", 0, c.session).Store(&sec); err != nil {
		return nil, fmt.Errorf("read the keyring item: %w", err)
	}
	return sec.Value, nil
}

func (s *secretServiceStore) Save(ctx context.Context, data []byte) error {
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer c.close(ctx)
	props := map[string]dbus.Variant{
		ssItem + ".Label":      dbus.MakeVariant(keychainLabel),
		ssItem + ".Attributes": dbus.MakeVariant(s.attrs()),
	}
	sec := ssSecret{Session: c.session, Parameters: []byte{}, Value: data, ContentType: "application/octet-stream"}
	var item, prompt dbus.ObjectPath
	if err := c.collection.CallWithContext(ctx, ssCollection+".CreateItem", 0, props, sec, true).Store(&item, &prompt); err != nil {
		return fmt.Errorf("write the keyring item: %w", err)
	}
	if prompt != ssNoPrompt {
		return errKeyringLocked
	}
	return nil
}

func (s *secretServiceStore) Delete(ctx context.Context) error {
	c, err := s.connect(ctx)
	if err != nil {
		return err
	}
	defer c.close(ctx)
	items, err := c.search(ctx, s.attrs())
	if err != nil {
		return err
	}
	for _, it := range items {
		var prompt dbus.ObjectPath
		if err := c.conn.Object(ssDest, it).CallWithContext(ctx, ssItem+".Delete", 0).Store(&prompt); err != nil {
			return fmt.Errorf("delete the keyring item: %w", err)
		}
		if prompt != ssNoPrompt {
			return errKeyringLocked
		}
	}
	return nil
}
