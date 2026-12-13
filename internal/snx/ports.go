package snx

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const imagePortPrefix = "user.snx.port."

type PortState string

const (
	PortActive   PortState = "active"
	PortReserved PortState = "reserved"
	portAdding   PortState = "adding"
	portRemoving PortState = "removing"
)

type Port struct {
	PublishInput
	ID    string    `json:"id"`
	Host  string    `json:"host"`
	State PortState `json:"state"`
}

var ErrPortBusy = errors.New("publication address unavailable")

type portLock struct {
	mu   sync.Mutex
	refs int
}

// Device updates and power transitions on the same instance must not overlap.
func (s *Service) lockPorts(id string) func() {
	s.portMu.Lock()
	lock := s.portLocks[id]
	if lock == nil {
		lock = &portLock{}
		s.portLocks[id] = lock
	}
	lock.refs++
	s.portMu.Unlock()
	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		s.portMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(s.portLocks, id)
		}
		s.portMu.Unlock()
	}
}

func validPortNumber(n int) bool { return n >= 1 && n <= 65535 }

func validatePort(id string, in PublishInput) error {
	if !validPortNumber(in.Port) || (in.HostPort != 0 && !validPortNumber(in.HostPort)) {
		return fault("invalid_request", id, errors.New("port numbers must be between 1 and 65535"))
	}
	if in.Protocol != "tcp" && in.Protocol != "udp" {
		return fault("invalid_request", id, errors.New("protocol must be tcp or udp"))
	}
	if in.Name != strings.TrimSpace(in.Name) {
		return fault("invalid_request", id, errors.New("publication name has surrounding whitespace"))
	}
	return nil
}

func imagePorts(img Image) ([]PublishInput, error) {
	var ports []PublishInput
	for key, val := range img.Properties {
		name, ok := strings.CutPrefix(key, imagePortPrefix)
		if !ok {
			continue
		}
		number, protocol, ok := strings.Cut(val, "/")
		n, err := strconv.Atoi(number)
		if !ok || err != nil || name == "" {
			return nil, fault("invalid_request", "", fmt.Errorf("invalid image property %s, expected a named port/protocol", key))
		}
		in := PublishInput{Name: name, Protocol: protocol, Port: n}
		if err = validatePort("", in); err != nil {
			return nil, fault("invalid_request", "", fmt.Errorf("image property %s: %w", key, err))
		}
		ports = append(ports, in)
	}
	slices.SortFunc(ports, func(a, b PublishInput) int { return strings.Compare(a.Name, b.Name) })
	return ports, nil
}

func listenIP(listen string) (string, error) {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsGlobalUnicast() || ip.Zone() != "" {
		return "", errors.New("publication requires a specific LAN IP")
	}
	return ip.Unmap().String(), nil
}

func (s *Service) Publish(ctx context.Context, id string, in PublishInput) (Port, error) {
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if err != nil {
		return Port{}, err
	}
	if b.ExpiresAt != nil && !s.now().Before(*b.ExpiresAt) {
		return Port{}, fault("expired", id, ErrExpired)
	}
	if b.State != Running {
		return Port{}, fault("busy", id, ErrBusy)
	}
	if err = validatePort(id, in); err != nil {
		return Port{}, err
	}
	if err = ctx.Err(); err != nil {
		return Port{}, err
	}
	return s.publish(context.WithoutCancel(ctx), id, in)
}

func (s *Service) publish(ctx context.Context, id string, in PublishInput) (Port, error) {
	row := s.db.sql.QueryRowContext(ctx, portSelect+` WHERE sandbox_id=? AND
		((? != '' AND name=?) OR (? = '' AND name IS NULL AND protocol=? AND port=?
		AND dynamic=? AND (dynamic OR host_port=?)))`,
		id, in.Name, in.Name, in.Name, in.Protocol, in.Port, in.HostPort == 0, in.HostPort)
	p, dynamic, err := scanPort(row)
	switch {
	case err == nil:
		if p.Protocol != in.Protocol || p.Port != in.Port || dynamic != (in.HostPort == 0) || (!dynamic && p.HostPort != in.HostPort) {
			return Port{}, fault("conflict", id, fmt.Errorf("publication name %q unavailable", in.Name))
		}
		switch p.State {
		case PortActive:
			return p, nil
		case portAdding:
			if err = s.dropPort(ctx, id, p); err != nil {
				return Port{}, err
			}
		default:
			return Port{}, fault("busy", id, ErrBusy)
		}
	case !errors.Is(err, sql.ErrNoRows):
		return Port{}, err
	}

	host, err := listenIP(s.cfg.Listen)
	if err != nil {
		return Port{}, fault("invalid_request", id, err)
	}
	first, last := in.HostPort, in.HostPort
	if in.HostPort == 0 {
		first, last = s.cfg.PortMin, s.cfg.PortMax
		if !validPortNumber(first) || !validPortNumber(last) || first > last {
			return Port{}, fault("invalid_request", id, errors.New("invalid dynamic publication range"))
		}
	}
	p = Port{ID: "port-" + newToken(), Host: host, PublishInput: in, State: portAdding}
	var name *string
	if in.Name != "" {
		name = &in.Name
	}
	for n := first; n <= last; n++ {
		p.HostPort = n
		res, err := s.db.sql.ExecContext(ctx, `INSERT INTO ports
			(id,sandbox_id,name,address,protocol,host_port,port,state,dynamic) VALUES(?,?,?,?,?,?,?,?,?)
			ON CONFLICT(address,protocol,host_port) DO NOTHING`,
			p.ID, id, name, p.Host, p.Protocol, p.HostPort, p.Port, p.State, in.HostPort == 0)
		if err != nil {
			return Port{}, err
		}
		inserted, err := res.RowsAffected()
		if err != nil {
			return Port{}, err
		}
		if inserted == 0 {
			continue
		}
		err = s.host.Proxy(ctx, id, p, true)
		if err == nil {
			_, err = s.db.sql.ExecContext(ctx, "UPDATE ports SET state=? WHERE id=?", PortActive, p.ID)
			if err == nil {
				p.State = PortActive
				return p, nil
			}
		}
		// If there was an uncertain host error, keep the reservation until
		// the device is confirmed absent.
		if cleanupErr := s.dropPort(ctx, id, p); cleanupErr != nil {
			return Port{}, errors.Join(portError(id, p, err), cleanupErr)
		}
		if !errors.Is(err, ErrPortBusy) {
			return Port{}, portError(id, p, err)
		}
	}
	if in.HostPort != 0 {
		return Port{}, portError(id, p, ErrPortBusy)
	}
	return Port{}, fault("port_busy", id, fmt.Errorf("%w in %s range %d–%d", ErrPortBusy, in.Protocol, first, last))
}

func portError(id string, p Port, err error) error {
	if errors.Is(err, ErrPortBusy) {
		f := fault("port_busy", id, err)
		f.Details["host"], f.Details["protocol"], f.Details["host_port"] = p.Host, p.Protocol, p.HostPort
		return f
	}
	return hostError(id, err)
}

const portSelect = "SELECT id,coalesce(name,''),address,protocol,host_port,port,state,dynamic FROM ports"

func scanPort(row interface{ Scan(...any) error }) (Port, bool, error) {
	var p Port
	var dynamic bool
	err := row.Scan(&p.ID, &p.Name, &p.Host, &p.Protocol, &p.HostPort, &p.Port, &p.State, &dynamic)
	return p, dynamic, err
}

func (s *Service) Ports(ctx context.Context, id string) ([]Port, error) {
	if _, err := s.Inspect(ctx, id); err != nil {
		return nil, err
	}
	return s.ports(ctx, id)
}

func (s *Service) ports(ctx context.Context, id string) ([]Port, error) {
	rows, err := s.db.sql.QueryContext(ctx, portSelect+" WHERE sandbox_id=? ORDER BY host_port,protocol,id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Port{}
	for rows.Next() {
		p, _, err := scanPort(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (s *Service) Unpublish(ctx context.Context, id, pid string) error {
	unlock := s.lockPorts(id)
	defer unlock()
	b, err := s.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if b.ExpiresAt != nil && !s.now().Before(*b.ExpiresAt) {
		return fault("expired", id, ErrExpired)
	}
	if b.State != Running && b.State != Stopped {
		return fault("busy", id, ErrBusy)
	}
	p, _, err := scanPort(s.db.sql.QueryRowContext(ctx, portSelect+" WHERE sandbox_id=? AND id=?", id, pid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = s.db.sql.ExecContext(ctx, "UPDATE ports SET state=? WHERE id=?", portRemoving, pid); err != nil {
		return err
	}
	return s.dropPort(context.WithoutCancel(ctx), id, p)
}

func (s *Service) dropPort(ctx context.Context, id string, p Port) error {
	if err := s.host.Proxy(ctx, id, p, false); err != nil {
		return hostError(id, err)
	}
	_, err := s.db.sql.ExecContext(ctx, "DELETE FROM ports WHERE id=?", p.ID)
	return err
}

// Detach all tracked devices without releasing any SQLite reservation.
func (s *Service) detachPorts(ctx context.Context, id string) error {
	ports, err := s.ports(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range ports {
		if proxyErr := s.host.Proxy(ctx, id, p, false); proxyErr != nil {
			err = errors.Join(err, hostError(id, proxyErr))
		}
	}
	return err
}

func (s *Service) stopPorts(ctx context.Context, id string) error {
	if err := s.detachPorts(ctx, id); err != nil {
		return err
	}
	tx, err := s.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM ports WHERE sandbox_id=? AND state IN (?,?)", id, portAdding, portRemoving); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ports SET state=? WHERE sandbox_id=?", PortReserved, id); err != nil {
		return err
	}
	return tx.Commit()
}

// restorePorts requires pending publication changes to have been reconciled.
func (s *Service) restorePorts(ctx context.Context, id string) error {
	ports, err := s.ports(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range ports {
		if err = s.host.Proxy(ctx, id, p, true); err != nil {
			return portError(id, p, err)
		}
	}
	_, err = s.db.sql.ExecContext(ctx, "UPDATE ports SET state=? WHERE sandbox_id=?", PortActive, id)
	return err
}

func (s *Service) reconcilePorts(ctx context.Context, id string) error {
	ports, err := s.ports(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range ports {
		if p.State == portAdding || p.State == portRemoving {
			err = errors.Join(err, s.dropPort(ctx, id, p))
		}
	}
	return err
}
