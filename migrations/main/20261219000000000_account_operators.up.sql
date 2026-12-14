-- The operators an account with the operator role sees (docs/console.md,
-- "Accounts and sign-in"). Admins see every operator; their links are kept
-- but unused.
CREATE TABLE account_operators (
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    operator   TEXT NOT NULL,
    PRIMARY KEY (account_id, operator)
) STRICT;
