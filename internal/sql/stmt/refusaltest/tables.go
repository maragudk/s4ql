package refusaltest

// Tables of the examples of [stmt.Refusals] and of the page of the dialect.
const Tables = `create table users (id text primary key, name text not null, email text, active int not null, score real, avatar blob, created text not null, age int) strict, without rowid;
create table posts (id int primary key, user_id text not null, title text not null, views int not null, rating real, parent int) strict, without rowid;
create table tags (id int primary key, post_id int not null, tag text not null) strict, without rowid;
create table events (id int primary key, doc text not null) strict, without rowid;
create index posts_user on posts (user_id);
create index users_email on users (email)`

// Rows of the [Tables] in the tests that run the examples.
const Rows = `insert into users values ('u1', 'Ann', 'ann@x', 1, 1.5, x'01', '2026-01-01', 30), ('u2', 'bob', null, 0, null, null, '2026-01-02', null), ('u3', 'Bob', 'bob@x', 1, -2.0, x'0203', '2026-01-03', 41), ('u4', 'cy', 'cy@x', 1, 0.0, null, '2026-01-03', 30);
insert into posts values (1, 'u1', 'One', 10, 4.5, null), (2, 'u1', 'two', 3, null, 1), (3, 'u2', 'Three', 10, 2.0, 1), (4, 'u3', 'four', 0, 2.0, 2);
insert into tags values (1, 1, 'go'), (2, 1, 'sql'), (3, 3, 'go');
insert into events values (1, '{"kind":"login","n":3,"ok":true,"user":{"name":"Ann"},"tags":["a","b"]}'), (2, '{"kind":"logout","n":12,"ok":false,"tags":[],"raw":"{\"x\":1}"}'), (3, '{"kind":null,"n":3}')`
