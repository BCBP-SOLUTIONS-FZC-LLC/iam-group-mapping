CREATE TYPE dept_role AS ENUM (
    'preparator',
    'reviewer',
    'approver'
);

CREATE TYPE tenant_role AS ENUM (
    'tenant_owner',
    'tenant_admin',
    'tender_admin',
    'member'
);
