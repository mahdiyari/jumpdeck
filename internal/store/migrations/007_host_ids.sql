-- Layouts can still name a host after it is deleted. Reserve those IDs on upgrade too.
CREATE TABLE host_sequence (last_id INTEGER NOT NULL);
INSERT INTO host_sequence SELECT max(
  coalesce((SELECT max(id) FROM hosts), 0),
  coalesce((SELECT max(j.atom) FROM ui_state, json_tree(ui_state.data) j
            WHERE j.key = 'hostId' AND j.type = 'integer'), 0)
);

CREATE TRIGGER remember_host_id AFTER INSERT ON hosts BEGIN
  UPDATE host_sequence SET last_id = max(last_id, NEW.id);
END;
