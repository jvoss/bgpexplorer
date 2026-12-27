-- Whether accounts of this site may sign in with a password, once an
-- administrator has decided. No row means that they may.
CREATE TABLE sign_in (
    one        boolean PRIMARY KEY DEFAULT true CHECK (one),
    passwords  boolean NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER live AFTER INSERT OR UPDATE OR DELETE ON sign_in FOR EACH STATEMENT EXECUTE FUNCTION announce_change('sign-in');
