-- A ready-made role for people and agents who may query data and nothing more, so that an administrator only has to assign it. A name that was ever taken, by a deleted role too, is left alone, as a sign-in group or a setting may still give it out. The fixed id is how the way back finds this row and no other.
WITH added AS (
    INSERT INTO roles (id, name, description, is_system)
    SELECT '6f2f6d0e-8a55-4c0b-9b1e-3d7c5a1e4f52', 'analyst', 'Query data in every source that answers queries. Goes beside user, which reads the catalog', true
     WHERE NOT EXISTS (SELECT 1 FROM roles WHERE lower(name) = 'analyst')
    RETURNING id
)
INSERT INTO role_permissions (role_id, permission_id)
SELECT a.id, p.id FROM added a, permissions p
 WHERE p.resource_type = 'assets' AND p.action = 'query';

---- create above / drop below ----

-- Service accounts that hold a role keep it from being deleted, so they let go of it first.
DELETE FROM service_account_roles WHERE role_id = '6f2f6d0e-8a55-4c0b-9b1e-3d7c5a1e4f52';
DELETE FROM roles WHERE id = '6f2f6d0e-8a55-4c0b-9b1e-3d7c5a1e4f52';
