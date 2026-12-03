-- What v0.7.0 changes in the schema.

-- The tools of an API connector a binding may use, by name. NULL is all of
-- them, including tools added later.
ALTER TABLE bindings ADD COLUMN tools text[];
