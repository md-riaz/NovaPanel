package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"novapanel/internal/id"
)

var ErrZoneManaged = errors.New("zone managed by another integration")
var ErrIntegrationHasDNSRecords = errors.New("integration has managed DNS records")
var ErrIntegrationZoneSetChanged = errors.New("integration zone set changed")
var ErrProviderZoneMismatch = errors.New("provider zone identity changed")

// SetCloudflareIntegration rotates an existing zone owner's credential atomically.
func (s *Store) SetCloudflareIntegration(ctx context.Context, newID string, sealed ACMESealed, zones map[string]string) (string, error) {
	if !id.Valid(newID) || !validACMESealed(sealed) || len(zones) == 0 {
		return "", errors.New("invalid integration")
	}
	selected := ""
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		for zone, providerID := range zones {
			if zone == "" || providerID == "" {
				return errors.New("invalid DNS zone")
			}
			var owner, kind string
			err := tx.QueryRowContext(ctx, `SELECT z.integration_id,i.kind FROM dns_zones z JOIN integrations i ON i.id=z.integration_id WHERE z.zone=?`, zone).Scan(&owner, &kind)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if kind != "cloudflare" || (selected != "" && selected != owner) {
				return ErrZoneManaged
			}
			selected = owner
		}
		now := s.clock.Now()
		if selected == "" {
			selected = newID
			if _, err := tx.ExecContext(ctx, `INSERT INTO integrations(id,kind,name,config_json,created) VALUES(?,'cloudflare','cloudflare','{}',?)`, selected, now); err != nil {
				return err
			}
			name := "integration:" + selected + ":token"
			if _, err := tx.ExecContext(ctx, `INSERT INTO secrets(id,name,nonce,ciphertext,created) VALUES(?,?,?,?,?)`, name, name, sealed.Nonce, sealed.Ciphertext, now); err != nil {
				return err
			}
		} else {
			name := "integration:" + selected + ":token"
			result, err := tx.ExecContext(ctx, `UPDATE secrets SET nonce=?,ciphertext=?,created=? WHERE id=? AND name=?`, sealed.Nonce, sealed.Ciphertext, now, name, name)
			if err = affected(result, err); err != nil {
				return err
			}
		}
		for zone, providerID := range zones {
			var owner, storedProviderID string
			err := tx.QueryRowContext(ctx, `SELECT integration_id,provider_zone_id FROM dns_zones WHERE zone=?`, zone).Scan(&owner, &storedProviderID)
			if err == nil {
				if owner != selected {
					return ErrZoneManaged
				}
				if storedProviderID != providerID {
					return ErrProviderZoneMismatch
				}
			} else if errors.Is(err, sql.ErrNoRows) {
				zoneID, err := id.New()
				if err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, `INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,?)`, zoneID, selected, zone, providerID, now); err != nil {
					return err
				}
			} else {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT zone FROM dns_zones WHERE integration_id=? ORDER BY zone`, selected)
		if err != nil {
			return err
		}
		var names []string
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			names = append(names, name)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		config, err := json.Marshal(struct {
			Kind  string   `json:"kind"`
			Zones []string `json:"zones"`
		}{"cloudflare", names})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE integrations SET config_json=? WHERE id=?`, string(config), selected)
		return err
	})
	if err != nil {
		return "", err
	}
	return selected, nil
}

func (s *Store) CreateIntegration(ctx context.Context, integrationID, config string, sealed ACMESealed, zones ...map[string]string) error {
	if !id.Valid(integrationID) || !validACMESealed(sealed) {
		return errors.New("invalid integration")
	}
	return s.Tx(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		name := "integration:" + integrationID + ":token"
		if _, err := tx.ExecContext(ctx, "INSERT INTO secrets(id,name,nonce,ciphertext,created) VALUES(?,?,?,?,?)", name, name, sealed.Nonce, sealed.Ciphertext, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO integrations(id,kind,name,config_json,created) VALUES(?,?,?,?,?)", integrationID, "cloudflare", "cloudflare", config, now); err != nil {
			return err
		}
		for _, entries := range zones {
			for zone, providerID := range entries {
				if zone == "" || providerID == "" {
					return errors.New("invalid DNS zone")
				}
				zoneID, err := id.New()
				if err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, "INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,?)", zoneID, integrationID, zone, providerID, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Store) DeleteIntegration(ctx context.Context, integrationID string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var records int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dns_records r JOIN dns_zones z ON z.id=r.zone_id WHERE z.integration_id=?`, integrationID).Scan(&records); err != nil {
			return err
		}
		if records != 0 {
			return ErrIntegrationHasDNSRecords
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM integrations WHERE id=?`, integrationID)
		if err = affected(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM secrets WHERE name=?`, "integration:"+integrationID+":token")
		return err
	})
}

func (s *Store) IntegrationZones(ctx context.Context, integrationID string) ([]string, error) {
	bindings, err := s.IntegrationZoneBindings(ctx, integrationID)
	if err != nil {
		return nil, err
	}
	zones := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		zones = append(zones, binding.Zone)
	}
	return zones, nil
}

func (s *Store) IntegrationZoneBindings(ctx context.Context, integrationID string) ([]DNSZone, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT z.id,z.integration_id,z.zone,z.provider_zone_id FROM integrations i LEFT JOIN dns_zones z ON z.integration_id=i.id WHERE i.id=? ORDER BY z.zone`, integrationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bindings []DNSZone
	found := false
	for rows.Next() {
		found = true
		var id, owner, zone, providerID sql.NullString
		if err := rows.Scan(&id, &owner, &zone, &providerID); err != nil {
			return nil, err
		}
		if zone.Valid {
			bindings = append(bindings, DNSZone{ID: id.String, IntegrationID: owner.String, Zone: zone.String, ProviderZoneID: providerID.String})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, sql.ErrNoRows
	}
	return bindings, nil
}

// CloudflareIntegrationForZones returns the single existing owner, if any.
func (s *Store) CloudflareIntegrationForZones(ctx context.Context, zones []string) (string, error) {
	selected := ""
	for _, zone := range zones {
		var owner, kind string
		err := s.db.QueryRowContext(ctx, `SELECT z.integration_id,i.kind FROM dns_zones z JOIN integrations i ON i.id=z.integration_id WHERE z.zone=?`, zone).Scan(&owner, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if kind != "cloudflare" || (selected != "" && selected != owner) {
			return "", ErrZoneManaged
		}
		selected = owner
	}
	return selected, nil
}

func (s *Store) RotateIntegrationToken(ctx context.Context, integrationID string, zoneIDs map[string]string, sealed ACMESealed) error {
	if !validACMESealed(sealed) {
		return errors.New("invalid integration credential")
	}
	name := "integration:" + integrationID + ":token"
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM integrations WHERE id=? AND kind='cloudflare'`, integrationID).Scan(&exists); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT zone,provider_zone_id FROM dns_zones WHERE integration_id=? ORDER BY zone`, integrationID)
		if err != nil {
			return err
		}
		current := map[string]string{}
		for rows.Next() {
			var zone, providerID string
			if err := rows.Scan(&zone, &providerID); err != nil {
				rows.Close()
				return err
			}
			current[zone] = providerID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(current) != len(zoneIDs) {
			return ErrIntegrationZoneSetChanged
		}
		for zone, providerID := range current {
			probedID, ok := zoneIDs[zone]
			if !ok {
				return ErrIntegrationZoneSetChanged
			}
			if probedID != providerID {
				return ErrProviderZoneMismatch
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE secrets SET nonce=?,ciphertext=?,created=? WHERE id=? AND name=?`, sealed.Nonce, sealed.Ciphertext, s.clock.Now(), name, name)
		return affected(res, err)
	})
}
