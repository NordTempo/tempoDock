-- Yearly salts (ADR 0122): one per UTC year, sealed like the daily ones,
-- for the person IDs of sites that remember visitors. A year's salt is
-- deleted once the year is over.
CREATE TABLE analytics_year_salts (
    year INTEGER PRIMARY KEY,
    salt BLOB NOT NULL
);
