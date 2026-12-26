CREATE TABLE moment_photos (
 story_id uuid NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
 position smallint NOT NULL CHECK (position BETWEEN 1 AND 8),
 photo bytea NOT NULL CHECK (octet_length(photo) BETWEEN 1 AND 1048576),
 PRIMARY KEY(story_id,position)
);
CREATE TABLE moment_likes (
 story_id uuid NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
 user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(story_id,user_id)
);
CREATE TABLE moment_comments (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 story_id uuid NOT NULL REFERENCES stories(id) ON DELETE CASCADE,
 user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 request_id uuid NOT NULL,
 body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 300),
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(story_id,user_id,request_id)
);
CREATE INDEX moment_comments_story ON moment_comments(story_id,created_at,id);

CREATE FUNCTION clear_deleted_moment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 DELETE FROM moment_photos WHERE story_id=NEW.id;
 DELETE FROM moment_comments WHERE story_id=NEW.id;
 DELETE FROM moment_likes WHERE story_id=NEW.id;
 RETURN NEW;
END;
$$;
CREATE TRIGGER clear_deleted_moment AFTER UPDATE OF deleted_at ON stories
 FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
 EXECUTE FUNCTION clear_deleted_moment();
