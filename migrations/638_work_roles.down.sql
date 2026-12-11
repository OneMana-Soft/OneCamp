UPDATE status_rules SET who = 'admins', roles = '{}' WHERE who = 'roles';
ALTER TABLE status_rules DROP CONSTRAINT IF EXISTS status_rules_who_check;
ALTER TABLE status_rules ADD CONSTRAINT status_rules_who_check CHECK (who IN ('anyone', 'admins', 'people'));
ALTER TABLE status_rules DROP COLUMN IF EXISTS roles;
DROP INDEX IF EXISTS project_roles_custom_role;
ALTER TABLE project_roles DROP COLUMN IF EXISTS custom_role_id;
DROP INDEX IF EXISTS uq_work_roles_name_live;
DROP TABLE IF EXISTS work_roles;
