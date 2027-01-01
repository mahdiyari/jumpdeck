CREATE TABLE bans (
    key   TEXT PRIMARY KEY, -- address, or the /64 network of an IPv6 address
    until INTEGER NOT NULL  -- unix seconds; kept for a while after that, as the next ban is longer
);
