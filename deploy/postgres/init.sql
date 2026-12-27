-- Runs once, when the data volume is first created.
CREATE DATABASE shop;
CREATE DATABASE payfake;

-- The auditor must never be able to change what it checks.
CREATE ROLE auditor LOGIN PASSWORD 'auditor';
GRANT pg_read_all_data TO auditor;
ALTER ROLE auditor SET default_transaction_read_only = on;
