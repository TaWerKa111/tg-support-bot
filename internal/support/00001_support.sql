-- +goose Up
CREATE TABLE contacts (
    user_id INTEGER PRIMARY KEY,
    current_ticket INTEGER,
    category TEXT NOT NULL DEFAULT 'Обращение',
    source TEXT NOT NULL DEFAULT '',
    menu INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE tickets (
    id INTEGER PRIMARY KEY,
    author INTEGER NOT NULL REFERENCES contacts(user_id),
    name TEXT NOT NULL,
    category TEXT NOT NULL,
    source TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','work','waiting','closed','spam')),
    revision INTEGER NOT NULL DEFAULT 1,
    prompt INTEGER NOT NULL DEFAULT 0,
    original INTEGER NOT NULL DEFAULT 0,
    content INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX blocked ON tickets(author) WHERE state='spam';
CREATE INDEX ideas ON tickets(category,id);
CREATE INDEX author_tickets ON tickets(author);

CREATE TABLE routes (
    chat INTEGER NOT NULL,
    message INTEGER NOT NULL,
    ticket INTEGER NOT NULL REFERENCES tickets(id),
    original INTEGER NOT NULL,
    PRIMARY KEY (chat, message)
);

CREATE TABLE receipts (
    update_id INTEGER PRIMARY KEY,
    ticket INTEGER REFERENCES tickets(id),
    step TEXT NOT NULL DEFAULT 'done' CHECK (step IN ('confirm','done')),
    sender INTEGER,
    received INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX recent ON receipts(sender,received) WHERE sender IS NOT NULL;

-- +goose Down
DROP TABLE receipts;
DROP TABLE routes;
DROP TABLE tickets;
DROP TABLE contacts;
