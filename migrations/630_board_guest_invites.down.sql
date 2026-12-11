-- Down 630: the invites' addresses go. An invite's grant stays, a live link
-- to its board with no address: the binary before it never names
-- invitee_email.
ALTER TABLE guest_grants DROP COLUMN IF EXISTS invitee_email;
