CREATE TABLE IF NOT EXISTS account (
	id    text PRIMARY KEY,
	state bigint NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS todo (
	account text NOT NULL REFERENCES account,
	id      text NOT NULL,
	title   text NOT NULL,
	done    boolean NOT NULL,
	PRIMARY KEY (account, id)
);
CREATE UNIQUE INDEX IF NOT EXISTS todo_title ON todo (account, lower(title));

-- One row for each change. It has no reference to todo, because it has to
-- outlive the item.
CREATE TABLE IF NOT EXISTS change (
	account text NOT NULL REFERENCES account,
	state   bigint NOT NULL,
	id      text NOT NULL,
	kind    text NOT NULL CHECK (kind IN ('created', 'updated', 'destroyed')),
	PRIMARY KEY (account, state)
);
