# Convenience targets for local development.

.PHONY: test-db

# Run the database-backed Go suites against a throwaway PostgreSQL database that
# scripts/test-db.sh creates and drops. It never touches the live/production
# database, and refuses to run if LATTICEOPS_TEST_DSN points at the live DB. Override
# TEST_DB_ROLE / TEST_DB_HOST / TEST_DB_NAME to match your local PostgreSQL.
test-db:
	./scripts/test-db.sh
