package relay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mburakdonmez/knoll/internal/billing"
	"github.com/mburakdonmez/knoll/internal/model"
)

// teamRow is a team as stored, billing state included.
type teamRow struct {
	ID            string
	Slug          string
	Name          string
	Settings      model.TeamSettings
	PaidSeats     int
	BillingStatus string
	BillingSince  time.Time
	Customer      string
	Subscription  string
	CreatedAt     time.Time
}

const teamCols = `t.id, t.slug, t.name, t.settings, t.paid_seats, t.billing_status, t.billing_since, t.stripe_customer, t.stripe_subscription, t.created_at`

func scanTeam(sc interface{ Scan(...any) error }) (teamRow, error) {
	var t teamRow
	var settings string
	var since, created int64
	if err := sc.Scan(&t.ID, &t.Slug, &t.Name, &settings, &t.PaidSeats, &t.BillingStatus, &since, &t.Customer, &t.Subscription, &created); err != nil {
		return teamRow{}, err
	}
	if settings != "" {
		_ = json.Unmarshal([]byte(settings), &t.Settings)
	}
	t.BillingSince, t.CreatedAt = fromMS(since), fromMS(created)
	return t, nil
}

func encodeSettings(s model.TeamSettings) string {
	if s.MemberNodeActions == nil && s.MemberDenActions == nil && s.MemberSecretActions == nil {
		return ""
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func insertTeam(ctx context.Context, q dbtx, t teamRow) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO teams(id, slug, name, settings, created_at) VALUES(?,?,?,?,?)`,
		t.ID, t.Slug, t.Name, encodeSettings(t.Settings), ms(t.CreatedAt))
	if isUnique(err) {
		return errSlugTaken
	}
	return err
}

// createTeam makes a team with owner as its owner. An empty slug is derived
// from the name. maxOwned > 0 limits the free teams the owner may own
// (paidTeam reports whether an owned team does not count).
func (s *store) createTeam(ctx context.Context, q dbtx, ownerID, name, slug string, maxOwned int, paidTeam func(teamRow) bool) (teamRow, error) {
	t := teamRow{ID: randomHex(8), Name: name, BillingStatus: billing.StatusNone, CreatedAt: s.now().UTC().Truncate(time.Millisecond)}
	if maxOwned > 0 {
		owned, err := s.ownedTeams(ctx, q, ownerID)
		if err != nil {
			return teamRow{}, err
		}
		free := 0
		for _, ot := range owned {
			if !paidTeam(ot) {
				free++
			}
		}
		if free >= maxOwned {
			return teamRow{}, errQuota
		}
	}
	var err error
	if slug == "" {
		if t.Slug, err = freeSlug(ctx, q, slugify(name)); err != nil {
			return teamRow{}, err
		}
	} else {
		t.Slug = slug
	}
	if err := insertTeam(ctx, q, t); err != nil {
		return teamRow{}, err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO members(team_id, user_id, role, joined_at) VALUES(?,?,?,?)`,
		t.ID, ownerID, model.RoleOwner, ms(t.CreatedAt)); err != nil {
		return teamRow{}, fmt.Errorf("insert owner: %w", err)
	}
	return t, nil
}

func (s *store) ownedTeams(ctx context.Context, q dbtx, userID string) ([]teamRow, error) {
	return s.queryTeams(ctx, q, `SELECT `+teamCols+` FROM teams t JOIN members m ON m.team_id = t.id
		WHERE m.user_id = ? AND m.role = 'owner' ORDER BY t.created_at, t.rowid`, userID)
}

func (s *store) queryTeams(ctx context.Context, q dbtx, query string, args ...any) ([]teamRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []teamRow
	for rows.Next() {
		t, err := scanTeam(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) team(ctx context.Context, id string) (teamRow, error) {
	t, err := scanTeam(s.db.QueryRowContext(ctx, `SELECT `+teamCols+` FROM teams t WHERE t.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return teamRow{}, errNotFound
	}
	return t, err
}

func (s *store) allTeams(ctx context.Context) ([]teamRow, error) {
	return s.queryTeams(ctx, s.db, `SELECT `+teamCols+` FROM teams t ORDER BY t.created_at, t.rowid`)
}

// membership is a user's team with their role and groups.
type membership struct {
	Team   teamRow
	Role   model.Role
	Groups []string
}

// userTeams lists the user's teams by name.
func (s *store) userTeams(ctx context.Context, userID string) ([]membership, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+teamCols+`, m.role FROM teams t JOIN members m ON m.team_id = t.id
		WHERE m.user_id = ? ORDER BY lower(t.name), t.created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []membership
	for rows.Next() {
		var m membership
		var settings, role string
		var since, created int64
		t := &m.Team
		if err := rows.Scan(&t.ID, &t.Slug, &t.Name, &settings, &t.PaidSeats, &t.BillingStatus, &since, &t.Customer, &t.Subscription, &created, &role); err != nil {
			return nil, err
		}
		if settings != "" {
			_ = json.Unmarshal([]byte(settings), &t.Settings)
		}
		t.BillingSince, t.CreatedAt, m.Role = fromMS(since), fromMS(created), model.Role(role)
		out = append(out, m)
	}
	return out, rows.Err()
}

// memberOf resolves a team by id or slug for a user who is a member.
func (s *store) memberOf(ctx context.Context, userID, ref string) (membership, error) {
	var m membership
	var role string
	row := s.db.QueryRowContext(ctx, `SELECT `+teamCols+`, m.role FROM teams t JOIN members m ON m.team_id = t.id
		WHERE m.user_id = ? AND (t.id = ? OR t.slug = ?) ORDER BY t.id = ? DESC LIMIT 1`, userID, ref, ref, ref)
	var settings string
	var since, created int64
	t := &m.Team
	err := row.Scan(&t.ID, &t.Slug, &t.Name, &settings, &t.PaidSeats, &t.BillingStatus, &since, &t.Customer, &t.Subscription, &created, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return membership{}, errNotFound
	}
	if err != nil {
		return membership{}, err
	}
	if settings != "" {
		_ = json.Unmarshal([]byte(settings), &t.Settings)
	}
	t.BillingSince, t.CreatedAt, m.Role = fromMS(since), fromMS(created), model.Role(role)
	m.Groups, err = s.userGroups(ctx, t.ID, userID)
	return m, err
}

func (s *store) userGroups(ctx context.Context, teamID, userID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT g.id FROM team_groups g JOIN group_members gm ON gm.group_id = g.id
		WHERE g.team_id = ? AND gm.user_id = ? ORDER BY g.id`, teamID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *store) updateTeam(ctx context.Context, id string, name *string, settings *model.TeamSettings) error {
	if name != nil {
		if _, err := s.db.ExecContext(ctx, `UPDATE teams SET name = ? WHERE id = ?`, *name, id); err != nil {
			return err
		}
	}
	if settings != nil {
		if _, err := s.db.ExecContext(ctx, `UPDATE teams SET settings = ? WHERE id = ?`, encodeSettings(*settings), id); err != nil {
			return err
		}
	}
	return nil
}

func (s *store) deleteTeam(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// den_meta and den_secrets go with the nodes, secrets with the
		// team (cascade). The secret audit has no foreign key.
		if _, err := tx.ExecContext(ctx, `DELETE FROM secret_audit WHERE team_id = ?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM teams WHERE id = ?`, id)
		return err
	})
}

// members

func (s *store) members(ctx context.Context, teamID string) ([]model.Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+`, m.role, m.joined_at FROM members m JOIN users u ON u.id = m.user_id
		WHERE m.team_id = ? ORDER BY m.joined_at, m.rowid`, teamID)
	if err != nil {
		return nil, err
	}
	var out []model.Member
	for rows.Next() {
		var u userRow
		var verified, disabled int
		var created, seen, joined int64
		var role string
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &verified, &disabled, &created, &seen, &role, &joined); err != nil {
			rows.Close()
			return nil, err
		}
		u.EmailVerified, u.CreatedAt = verified != 0, fromMS(created)
		out = append(out, model.Member{User: u.User, Role: model.Role(role), JoinedAt: fromMS(joined), Groups: []string{}})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	gm, err := s.groupMembership(ctx, teamID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if g := gm[out[i].User.ID]; g != nil {
			out[i].Groups = g
		}
	}
	if out == nil {
		out = []model.Member{}
	}
	return out, nil
}

// groupMembership maps user id -> group ids in one team.
func (s *store) groupMembership(ctx context.Context, teamID string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT gm.user_id, g.id FROM team_groups g JOIN group_members gm ON gm.group_id = g.id
		WHERE g.team_id = ? ORDER BY g.id`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var u, g string
		if err := rows.Scan(&u, &g); err != nil {
			return nil, err
		}
		out[u] = append(out[u], g)
	}
	return out, rows.Err()
}

func (s *store) memberRole(ctx context.Context, q dbtx, teamID, userID string) (model.Role, error) {
	var role string
	err := q.QueryRowContext(ctx, `SELECT role FROM members WHERE team_id = ? AND user_id = ?`, teamID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNotFound
	}
	return model.Role(role), err
}

func countOwners(ctx context.Context, q dbtx, teamID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM members WHERE team_id = ? AND role = 'owner'`, teamID).Scan(&n)
	return n, err
}

var errLastOwner = errors.New("a team keeps at least one owner")

// setRole changes a member's role. The last owner cannot step down.
func (s *store) setRole(ctx context.Context, teamID, userID string, role model.Role) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.memberRole(ctx, tx, teamID, userID)
		if err != nil {
			return err
		}
		if cur == model.RoleOwner && role != model.RoleOwner {
			n, err := countOwners(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if n <= 1 {
				return errLastOwner
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE members SET role = ? WHERE team_id = ? AND user_id = ?`, role, teamID, userID)
		return err
	})
}

// removeMember drops a member, their groups in the team and their API
// tokens scoped to it. The last owner cannot leave.
func (s *store) removeMember(ctx context.Context, teamID, userID string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := s.memberRole(ctx, tx, teamID, userID)
		if err != nil {
			return err
		}
		if cur == model.RoleOwner {
			n, err := countOwners(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if n <= 1 {
				return errLastOwner
			}
		}
		for _, q := range []string{
			`DELETE FROM members WHERE team_id = ? AND user_id = ?`,
			`DELETE FROM group_members WHERE user_id = ?2 AND group_id IN (SELECT id FROM team_groups WHERE team_id = ?1)`,
			`DELETE FROM api_tokens WHERE team_id = ? AND user_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, teamID, userID); err != nil {
				return err
			}
		}
		return nil
	})
}

// addMember inserts a member; an existing member keeps their role.
func addMember(ctx context.Context, q dbtx, teamID, userID string, role model.Role, at time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO members(team_id, user_id, role, joined_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`,
		teamID, userID, role, ms(at))
	return err
}

// counts

// countMembers is members plus pending (unexpired, not accepted) invites.
func (s *store) countMembers(ctx context.Context, q dbtx, teamID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM members WHERE team_id = ?1) +
		(SELECT COUNT(*) FROM invites WHERE team_id = ?1 AND accepted_at = 0 AND expires_at > ?2)`, teamID, ms(s.now())).Scan(&n)
	return n, err
}

func (s *store) countNodes(ctx context.Context, q dbtx, teamID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE team_id = ?`, teamID).Scan(&n)
	return n, err
}

func (s *store) countDens(ctx context.Context, teamID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM den_meta WHERE team_id = ?`, teamID).Scan(&n)
	return n, err
}

// groups

func (s *store) groups(ctx context.Context, teamID string) ([]model.Group, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM team_groups WHERE team_id = ? ORDER BY lower(name)`, teamID)
	if err != nil {
		return nil, err
	}
	var out []model.Group
	for rows.Next() {
		g := model.Group{Members: []string{}}
		if err := rows.Scan(&g.ID, &g.Name); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	gm, err := s.groupMembership(ctx, teamID)
	if err != nil {
		return nil, err
	}
	for u, gs := range gm {
		for _, gid := range gs {
			for i := range out {
				if out[i].ID == gid {
					out[i].Members = append(out[i].Members, u)
				}
			}
		}
	}
	for i := range out {
		slices.Sort(out[i].Members)
	}
	if out == nil {
		out = []model.Group{}
	}
	return out, nil
}

func (s *store) group(ctx context.Context, teamID, id string) (model.Group, error) {
	gs, err := s.groups(ctx, teamID)
	if err != nil {
		return model.Group{}, err
	}
	for _, g := range gs {
		if g.ID == id {
			return g, nil
		}
	}
	return model.Group{}, errNotFound
}

var errNotMember = errors.New("every group member must be a member of the team")
var errNameTaken = errors.New("a group with this name exists")

// saveGroup creates (id == "") or updates a group. members nil keeps them.
func (s *store) saveGroup(ctx context.Context, teamID, id, name string, members *[]string) (string, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if id == "" {
			id = randomHex(8)
			if _, err := tx.ExecContext(ctx, `INSERT INTO team_groups(id, team_id, name) VALUES(?,?,?)`, id, teamID, name); err != nil {
				if isUnique(err) {
					return errNameTaken
				}
				return err
			}
		} else {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM team_groups WHERE id = ? AND team_id = ?`, id, teamID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return errNotFound
			}
			if name != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE team_groups SET name = ? WHERE id = ?`, name, id); err != nil {
					if isUnique(err) {
						return errNameTaken
					}
					return err
				}
			}
		}
		if members == nil {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_members WHERE group_id = ?`, id); err != nil {
			return err
		}
		for _, u := range *members {
			if _, err := s.memberRole(ctx, tx, teamID, u); errors.Is(err, errNotFound) {
				return errNotMember
			} else if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO group_members(group_id, user_id) VALUES(?,?)`, id, u); err != nil {
				return err
			}
		}
		return nil
	})
	return id, err
}

func (s *store) deleteGroup(ctx context.Context, teamID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM team_groups WHERE id = ? AND team_id = ?`, id, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// rules

func (s *store) rules(ctx context.Context, teamID string) ([]model.Rule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, subject, resource, actions, effect, note, created_by, created_at
		FROM rules WHERE team_id = ? ORDER BY rowid`, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Rule{}
	for rows.Next() {
		var r model.Rule
		var actions string
		var created int64
		if err := rows.Scan(&r.ID, &r.Subject, &r.Resource, &actions, &r.Effect, &r.Note, &r.CreatedBy, &created); err != nil {
			return nil, err
		}
		r.Actions, r.CreatedAt = decodeList(actions), fromMS(created)
		out = append(out, r)
	}
	return out, rows.Err()
}

// saveRule creates (id == "") or replaces a rule.
func (s *store) saveRule(ctx context.Context, teamID, id, userID string, req model.RuleRequest) (model.Rule, error) {
	r := model.Rule{ID: id, Subject: req.Subject, Resource: req.Resource, Actions: req.Actions, Effect: req.Effect, Note: req.Note,
		CreatedBy: userID, CreatedAt: s.now().UTC().Truncate(time.Millisecond)}
	if id == "" {
		r.ID = randomHex(8)
		_, err := s.db.ExecContext(ctx, `INSERT INTO rules(id, team_id, subject, resource, actions, effect, note, created_by, created_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, teamID, r.Subject, r.Resource, encodeList(r.Actions), r.Effect, r.Note, userID, ms(r.CreatedAt))
		return r, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE rules SET subject = ?, resource = ?, actions = ?, effect = ?, note = ?, created_by = ?, created_at = ?
		WHERE id = ? AND team_id = ?`, r.Subject, r.Resource, encodeList(r.Actions), r.Effect, r.Note, userID, ms(r.CreatedAt), id, teamID)
	if err != nil {
		return model.Rule{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return model.Rule{}, errNotFound
	}
	return r, nil
}

func (s *store) deleteRule(ctx context.Context, teamID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM rules WHERE id = ? AND team_id = ?`, id, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// invites

type inviteRow struct {
	model.Invite
	TeamID    string
	LinkToken string
}

const inviteCols = `id, team_id, email, role, link_token, emailed, created_by, created_at, expires_at, accepted_at`

func scanInvite(sc interface{ Scan(...any) error }) (inviteRow, error) {
	var iv inviteRow
	var role string
	var emailed int
	var created, exp, acc int64
	if err := sc.Scan(&iv.ID, &iv.TeamID, &iv.Email, &role, &iv.LinkToken, &emailed, &iv.CreatedBy, &created, &exp, &acc); err != nil {
		return inviteRow{}, err
	}
	iv.Role, iv.Emailed, iv.ExpiresAt, iv.AcceptedAt = model.Role(role), emailed != 0, fromMS(exp), msPtr(acc)
	return iv, nil
}

var errAlreadyMember = errors.New("this person is already a member of the team")

// createInvite stores an invite unless the team is at maxMembers (members
// plus pending invites; 0 = no limit). An earlier pending invite for the
// same email is replaced. keepToken stores the token so managers can see
// the link later (no mail service).
func (s *store) createInvite(ctx context.Context, teamID, email string, role model.Role, by string, maxMembers int, keepToken bool) (inviteRow, string, error) {
	token := newToken(prefixInvite)
	now := s.now().UTC().Truncate(time.Millisecond)
	iv := inviteRow{TeamID: teamID, Invite: model.Invite{ID: randomHex(8), Email: email, Role: role, CreatedBy: by, ExpiresAt: now.Add(InviteTTL)}}
	if keepToken {
		iv.LinkToken = token
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM members m JOIN users u ON u.id = m.user_id WHERE m.team_id = ? AND u.email = ?`,
			teamID, email).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return errAlreadyMember
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE team_id = ? AND email = ? AND accepted_at = 0`, teamID, email); err != nil {
			return err
		}
		if maxMembers > 0 {
			count, err := s.countMembers(ctx, tx, teamID)
			if err != nil {
				return err
			}
			if count >= maxMembers {
				return errQuota
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO invites(id, team_id, email, role, token_hash, link_token, created_by, created_at, expires_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, iv.ID, teamID, email, role, hashToken(token), iv.LinkToken, by, ms(now), ms(iv.ExpiresAt))
		return err
	})
	return iv, token, err
}

func (s *store) setInviteEmailed(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE invites SET emailed = 1 WHERE id = ?`, id)
	return err
}

// invites lists the pending and accepted invites of a team (not expired ones).
func (s *store) invites(ctx context.Context, teamID string) ([]inviteRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inviteCols+` FROM invites WHERE team_id = ? AND (accepted_at != 0 OR expires_at > ?)
		ORDER BY created_at DESC, rowid DESC`, teamID, ms(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []inviteRow
	for rows.Next() {
		iv, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, iv)
	}
	return out, rows.Err()
}

func (s *store) deleteInvite(ctx context.Context, teamID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE id = ? AND team_id = ?`, id, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound
	}
	return nil
}

// inviteByToken finds a pending, unexpired invite.
func (s *store) inviteByToken(ctx context.Context, q dbtx, token string) (inviteRow, error) {
	iv, err := scanInvite(q.QueryRowContext(ctx, `SELECT `+inviteCols+` FROM invites WHERE token_hash = ? AND accepted_at = 0 AND expires_at > ?`,
		hashToken(token), ms(s.now())))
	if errors.Is(err, sql.ErrNoRows) {
		return inviteRow{}, errNotFound
	}
	return iv, err
}

var errInviteEmail = errors.New("this invite is for another email address")

// acceptInvite makes userID (whose email must match) a member and marks the
// invite used. The seat was counted while the invite was pending.
func (s *store) acceptInvite(ctx context.Context, q dbtx, token string, user model.User) (inviteRow, error) {
	iv, err := s.inviteByToken(ctx, q, token)
	if err != nil {
		return inviteRow{}, err
	}
	if iv.Email != user.Email {
		return inviteRow{}, errInviteEmail
	}
	now := s.now()
	if _, err := q.ExecContext(ctx, `UPDATE invites SET accepted_at = ? WHERE id = ?`, ms(now), iv.ID); err != nil {
		return inviteRow{}, err
	}
	if err := addMember(ctx, q, iv.TeamID, user.ID, iv.Role, now); err != nil {
		return inviteRow{}, err
	}
	if err := s.setVerified(ctx, q, user.ID); err != nil {
		return inviteRow{}, err
	}
	return iv, nil
}

// billing.Store on relay.db

type billingStore struct{ s *store }

var _ billing.Store = billingStore{}

func (b billingStore) TeamBilling(ctx context.Context, teamID string) (string, string, int, string, error) {
	t, err := b.s.team(ctx, teamID)
	if errors.Is(err, errNotFound) {
		return "", "", 0, "", fmt.Errorf("team %s: %w", teamID, billing.ErrUnknownTeam)
	}
	if err != nil {
		return "", "", 0, "", err
	}
	return t.Customer, t.Subscription, t.PaidSeats, t.BillingStatus, nil
}

// SetTeamBilling stores the billing state; billing_since records when the
// status last changed (start of the past_due grace period).
func (b billingStore) SetTeamBilling(ctx context.Context, teamID string, paidSeats int, status, customerID, subscriptionID string) error {
	if status == "" {
		status = billing.StatusNone
	}
	res, err := b.s.db.ExecContext(ctx, `UPDATE teams SET paid_seats = ?,
		billing_since = CASE WHEN billing_status = ? THEN billing_since ELSE ? END,
		billing_status = ?, stripe_customer = ?, stripe_subscription = ? WHERE id = ?`,
		max(paidSeats, 0), status, ms(b.s.now()), status, customerID, subscriptionID, teamID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("team %s: %w", teamID, billing.ErrUnknownTeam)
	}
	return nil
}
