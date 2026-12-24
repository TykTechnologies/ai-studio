package models

// IDsPerQuery is how many IDs one statement lists (id IN ?) at most. A
// statement takes a limited number of values: 32,766 on SQLite and 65,535
// on Postgres.
const IDsPerQuery = 5000
