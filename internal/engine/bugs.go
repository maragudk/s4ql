package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

// bugs that the tests of this package plant in it, to show that their checks find them. Each field
// switches on one wrong decision, where the right one is made, and the comment there says "the
// planted bug".
//
// The zero value plants nothing. A value is the field of [Options] that is not exported, and nothing
// in this package sets it but its tests.
type bugs struct {
	// Keep a borrowed value in the group key, the input spool, a held body, a window partition, or the sort of joined rows.
	aliasGroup, aliasSpool, aliasBody, aliasPartition, aliasSorted bool
	// skipUnique makes an insert write its row without the check that the table has no row with its
	// primary key, so that the row replaces one.
	skipUnique bool
	// ackUnknown makes a statement whose commit has an unknown outcome succeed.
	ackUnknown bool
	// checkOutside makes an insert check its table, its column, and its key in a read transaction
	// before its write transaction, and write its row there without the check.
	checkOutside bool
	// keepOpen makes a write statement that fails leave its write transaction open.
	keepOpen bool
	// keepRead makes [Rows.Close] of rows that no loop has read leave the read transaction open.
	keepRead bool
	// argsNext makes a statement of its own that changes the database run with each integer argument
	// plus one, while its caller gave the argument.
	argsNext bool
	// heldRowsGoOn makes the rows that a query of a write transaction holds outside the cache, such as
	// those of an ORDER BY, go on after the instance has ended the transaction.
	heldRowsGoOn bool
	// keepFailed makes a statement that fails in a write transaction after its savepoint annotate
	// the transaction and release the savepoint, so that the statement is kept as if it had
	// succeeded.
	keepFailed bool
	// keepTooBig makes a statement that fails with `string or blob too big` in a write transaction keep the
	// rows that it changed before the one that failed.
	keepTooBig bool
	// readNewest makes each statement of a read-only transaction read the newest state that is
	// committed, and not the state of the beginning of the transaction.
	readNewest bool
	// rollbackKeeps makes the roll back of a write transaction with one write commit it instead.
	rollbackKeeps bool
	// convertReal makes an insert of a real that is a whole number into an INT or INTEGER column
	// store the integer, as SQLite converts it also in a STRICT table, where s4ql refuses a value of
	// another type than its column.
	convertReal bool
	// listOrder makes an insert with a list of columns give its values to the columns of the table in
	// the order of the list, the first value to the first column, and not to the columns that the
	// list names.
	listOrder bool
	// zeroLeftOut makes an insert with a list of columns give a column that takes NULL, has no
	// default, and that the list leaves out the zero value of its type, 0, 0.0, the empty text, or the
	// empty blob, in place of NULL.
	zeroLeftOut bool
	// nullDefault makes an insert with a list of columns give a column with a default that the list
	// leaves out NULL in place of its default, of its own and in a transaction.
	nullDefault bool
	// openBound makes a scan by one or two bounds of a key read a closed bound, of <= or >=, as
	// open, so that it leaves out the row whose key is the bound, which the filter above it would
	// give.
	openBound bool
	// changeNothing makes an update and a delete find no row, change nothing, and report a count of 0,
	// as a statement does that finds no row, so that a transaction of it alone commits nothing.
	changeNothing bool
	// keepOldKey makes an update that gives a row a new key write the row under the new key and leave
	// the row of the old key, so that the table holds the row twice, with the count that SQLite gives.
	keepOldKey bool
	// pinByPlace makes the fitting of the conditions to the key of an index or of the primary key
	// look for the pin of the n-th column of the key among the conditions on the n-th column of the
	// table, and not on the column itself, so that a scan pins a column to the value of another.
	pinByPlace bool
	// replaceExisting makes a create table with IF NOT EXISTS of a table that exists drop that table
	// and create the table of the statement, where SQLite does nothing.
	replaceExisting bool
	// unturnedBound makes the fitting of the conditions to the key of an index or of the primary key
	// bound a column by a condition with its value on the left, of slice 12, with the operator as the
	// text writes it, and not turned round, so that `5 < a` bounds a from above, and the scan reads
	// the rows below 5, of which the filter above it gives none.
	unturnedBound bool
	// turnMixed makes a key deliver the order of an ORDER BY whose columns are in the direction of the
	// key and in the other both, of slice 13, as if each were in the direction of the first of them
	// against the key, so that the rows of a column in the other direction come in the wrong order.
	turnMixed bool
	// limitFirst makes a query with ORDER BY and LIMIT whose rows are sorted take the first rows of its
	// access, as many as the LIMIT keeps, and sort those, in place of the first rows of the sort.
	limitFirst bool
	// ascendLast makes a sort of the rows of a query with ORDER BY sort by its last column ascending,
	// also where the column is descending.
	ascendLast bool
	// skipGap makes a key deliver the order of an ORDER BY that names its columns with a gap, of slice
	// 13, as if the columns of the key after the first that the ORDER BY names, and that it does not
	// name, were not in the key, so that a key (x, y, z) delivers ORDER BY x, z, and the rows come in
	// the order of y where x ties.
	skipGap bool
	// lastIndexWins makes the choice of an access, at run time, take the indexes of the table in the
	// reverse of the order in which they were created, so that of two indexes that the rules rank
	// alike, the one created last wins, where the rules choose the one created first.
	lastIndexWins bool
	// rowsOfFailed makes an insert, an update, or a delete with RETURNING of its own through
	// [Conn.Query] whose commit fails give its rows without the error, as if the commit had
	// succeeded, of slice 14.
	rowsOfFailed bool
	// oldValues makes an update with RETURNING give each row as it was before the update, and not
	// with the values that the update gave it.
	oldValues bool
	// deleteNone makes a delete with RETURNING give no row, as if it deleted none, with the count of
	// the rows that it deleted.
	deleteNone bool
	// dropLast makes a statement with RETURNING that changes two rows or more leave out the last row
	// that it changed, in the order of the key.
	dropLast bool
	// starKeyFirst makes RETURNING * give the column of the primary key first and then the others in
	// the order of the table, as the record of a row without rowid holds them, and not all of them in
	// the order of the table.
	starKeyFirst bool
	// lastRow makes a scalar subquery of slice 15 read every row of its access, past its LIMIT and past
	// a second row, and give the value of the last, where it gives the value of its one row, of its
	// first with LIMIT 1, and fails at a second row otherwise. So it gives a value where the error of a
	// second row is due, and the value of another row than the first with LIMIT 1.
	lastRow bool
	// firstNotNull makes a scalar subquery pass over every row of its access whose value is NULL, so
	// that it gives NULL where every row has NULL, and counts only the other rows for its LIMIT and for
	// the error of a second row.
	firstNotNull bool
	// ownChanges makes an update or a delete with a scalar subquery change the rows that it finds one at
	// a time, and compute its subqueries again after each change, so that a subquery of the table that
	// it changes sees the rows that it changed, where SQLite computes each once, before it changes any.
	ownChanges bool
	// keepValue makes a scalar subquery keep its value from the last run of a statement whose plan
	// prints as its own, as a prepared statement could, also when the arguments or the rows changed
	// since.
	keepValue bool
	// noRowMatches makes a scalar subquery that finds no row make its comparison true of every row whose
	// column is not NULL, where the comparison of a column with NULL is never true.
	noRowMatches bool
	// outsideTx makes a scalar subquery of an update or a delete in a transaction read the newest state
	// that is committed, and not the state of its transaction with the changes of the statements before
	// it.
	outsideTx bool
	// swapSubqueries makes a statement with two scalar subqueries or more give the first the value of
	// the second and the second that of the first.
	swapSubqueries bool
	// limitZeroRow makes a scalar subquery with LIMIT 0 give the value of its first row, where it gives
	// no row and its value is NULL.
	limitZeroRow bool
	// orderIgnored makes a scalar subquery with an ORDER BY and a LIMIT read its rows by the access that
	// its conditions alone choose, forward, and not in the order of its ORDER BY. A subquery without a
	// LIMIT reads so without the bug, and one with a LIMIT of 2 or more fails at its second row in
	// either order, so the bug changes a value only with LIMIT 1 and an ORDER BY that the access does
	// not deliver.
	orderIgnored bool
	// firstOfSeveral makes a scalar subquery that finds a second row stop at its first and give its
	// value, as SQLite does, where it fails with the error of a second row.
	firstOfSeveral bool
	// setFromNew makes an update compute each value of its SET from the row as the assignments before
	// it in the order of the text left it, and not from the row as it was before the statement, also a
	// column alone that it copies.
	setFromNew bool
	// nullCompares makes a comparison that is computed for each row, of arithmetic or of a column with
	// a column, true where a side is NULL, where it is neither true nor false.
	nullCompares bool
	// evalStops makes an update whose SET fails with an evaluation error on a row stop there and
	// succeed, with the rows that it changed before that row, and their count.
	evalStops bool
	// errorSkipsRow makes a comparison that is computed for each row, and fails with an evaluation
	// error on a row, false for that row, so that the statement leaves the row out and goes on.
	errorSkipsRow bool
	// copyAcross makes an update copy a column alone into a column of another class, as `set r = i` of
	// an INT column into a REAL one, where s4ql refuses it, and stores the value as it is.
	copyAcross bool
	// constantsServeNothing makes a comparison with an expression without a column serve no access, as
	// one that is computed for each row, so that a statement reads more rows than the rules choose.
	constantsServeNothing bool
	// copySelf makes an update that copies a column alone, as `set a = b`, give the column the value
	// that it had, and not that of the column that it names.
	copySelf bool
	// oneCommit makes [Conn.ExecAll] run the statements of a text of several outside a transaction in
	// a write transaction of its own, which commits them all in one commit when the text ends, also
	// after a statement that failed.
	oneCommit bool
	// goOn makes ExecAll go on after a statement of a text that fails, and give the error of the first
	// that failed when the text ends.
	goOn bool
	// commitFailed makes a statement of a text of several outside a transaction that fails while it
	// runs, after its checks, commit what it changed before it failed, and give its error.
	commitFailed bool
	// commitLater makes a write of a text of several outside a transaction that another statement of
	// the text follows succeed, and log its event, with its write transaction open, which commits when
	// the next statement starts or the text ends, whatever the commit gives.
	commitLater bool
	// annotateText makes each statement of a text of several annotate its write with the whole text,
	// and not with its own.
	annotateText bool
	// undoInTx makes a statement of a text of several in a write transaction that fails after the
	// first statement of the text roll the transaction back, with what the statements before it did,
	// and begin a new one.
	undoInTx bool
	// firstResult makes ExecAll give the result of the first statement of the text that sets the count
	// of changes, and not of the last.
	firstResult bool
	// nothingWrites makes an upsert with DO NOTHING whose row meets a row of its key write its row over
	// that row, with a count of 0 and no row of RETURNING, as if it did nothing.
	nothingWrites bool
	// whereIgnored makes an upsert with DO UPDATE whose row meets a row of its key change that row
	// also where the WHERE of DO UPDATE does not hold for it.
	whereIgnored bool
	// excludedOld makes DO UPDATE read excluded.c from the row of the table, and not from the row that
	// the insert proposes.
	excludedOld bool
	// countNoInsert makes an upsert whose row meets no row of its key look for the key first, and give
	// its row in RETURNING and a count of 1 without inserting it.
	countNoInsert bool
	// returnProposed makes the RETURNING of an upsert whose DO UPDATE changes a row give the row that
	// the insert proposes, and not the row as DO UPDATE wrote it.
	returnProposed bool
	// partsOnConflict makes DO UPDATE leave out the computation of its parts without a column before
	// the insert, so that a part inside an expression with a column fails only on the row of a
	// conflict, with its expression, and an upsert whose row meets no row of its key inserts it where
	// the rule fails it. A whole value without a column is still computed before the insert.
	partsOnConflict bool
	// anyTarget makes an upsert take a target of other columns than the primary key as if it were the
	// key, where SQLite refuses it.
	anyTarget bool
	// unsortedAlias makes a query with an ORDER BY of an alias of an expression compute the keys of its
	// rows and give the rows in the order of its access, without the sort.
	unsortedAlias bool
	// descAscends makes the sort of a query by an alias of an expression take each key of its ORDER BY
	// ascending, also where it is descending.
	descAscends bool
	// listBeforeLimit makes a query with a LIMIT and expressions in its select list compute the
	// expressions of every row that its access gives before the LIMIT cuts the rows, so that an
	// expression that fails on a row after the last that it gives fails the query, before its first
	// row.
	listBeforeLimit bool
	// keyFailsLate makes the sort of a query by an alias of an expression give the sorted prefix
	// before the error of a key.
	keyFailsLate bool
	// nullComparesZero makes a comparison as a result column give 0 where a side is NULL, as a
	// condition that is not true, where it gives NULL.
	nullComparesZero bool
	// notNullIsNull makes IS NOT NULL as a result column give what IS NULL gives.
	notNullIsNull bool
	// existsAlways makes EXISTS give 1 also where no row of its table passes its WHERE.
	existsAlways bool
	// existsComputesList makes EXISTS compute its select list on the first row that passes its WHERE,
	// so that an expression of it that fails there fails the statement, where SQLite computes none.
	existsComputesList bool
	// existsReadsOn makes EXISTS read every row of its access, past the first that passes its WHERE, so
	// that an evaluation error of a row after that one fails the statement.
	existsReadsOn bool
	// limitZeroComputes makes a select with LIMIT 0 compute its subqueries, where it computes none.
	limitZeroComputes bool
	// subqueriesReversed makes a statement compute its subqueries in the reverse of the order of the
	// text, so that of two that fail the last in the text gives its error.
	subqueriesReversed bool
	// existsAgain makes an update or a delete with EXISTS in its WHERE compute its subqueries again after
	// each row that it changes, so that an EXISTS sees the rows as the statement left them, where it is
	// computed once, before the statement changes a row.
	existsAgain bool
	// noFromTwice makes a select without FROM give its one row twice.
	noFromTwice bool
	// aliasLost makes a result column with an alias take the name that it has without one: the name of
	// its column, or the text of its value.
	aliasLost bool
	// nullTakesDefault makes an insert that gives NULL to a column whose default is an expression
	// compute the default, as if it left the column out.
	nullTakesDefault bool
	// uniqueFirst makes an insert without ON CONFLICT that computes a default and gives its key a value
	// other than NULL look for the key before it computes, and fail with UNIQUE where the table has a
	// row of the key, so that an error of a default, and NOT NULL, which come first, are never given
	// there.
	uniqueFirst bool
	// defaultKept remembers a default expression until a local CREATE or DROP.
	defaultKept bool
	// tableKept, accessKept, indexesKept, and columnsKept invalidate the schema only
	// on local DDL. Each holds one part of it across transactions.
	tableKept, accessKept, indexesKept, columnsKept bool
	// defaultErrorNull makes the evaluation error of a default, such as a division by zero or an
	// overflow, give NULL, as SQLite gives it for a division by zero, in place of the error. A text or
	// a blob longer than the length limit still fails.
	defaultErrorNull bool
	// operandsReversed makes the reading of the stored tree of a default give the operands of each
	// operation of two in the reverse order, so that `5 - 2` computes `2 - 5`.
	operandsReversed bool
	// excludedNoDefault makes DO UPDATE read excluded.c of a column that the insert leaves out, and
	// whose default is an expression, as NULL, and not as the value that the default computed.
	excludedNoDefault bool
	// randomOnce makes an update compute a value of SET that calls randomblob and names no column once,
	// before it reads a row, as it computes a value without a column, and not for each row that it
	// changes.
	randomOnce bool
	// randomServes makes a comparison of a WHERE with a value that calls randomblob and names no column,
	// also an element of IN, a constant, computed once before the rows are read, which serves the
	// access as any constant does, where randomblob is computed for each row that reaches it and serves
	// no access.
	randomServes bool
	// timePerExpression makes each expression of a statement that reads the time read the clock, and
	// not the statement once.
	timePerExpression bool
	// timePerRow makes an update compute each value of SET that reads the time for each row that it
	// changes, at a reading of the clock of the row.
	timePerRow bool
	// timePerSubquery makes the conditions and the results of a subquery read a time of their own.
	timePerSubquery bool
	// timeKept gives every statement of an instance the time of its first statement that read it.
	timeKept bool
	// timeOfTx gives every statement of a transaction the time of its first statement, as PostgreSQL
	// gives it.
	timeOfTx bool
	// timeLocal gives a statement the time of a zone two hours east of UTC.
	timeLocal bool
	// timeRounded rounds the time of a statement to the nearest second, where the texts and unixepoch
	// cut it off.
	timeRounded bool
	// timeWholeSeconds cuts the milliseconds off the time of a statement, which julianday and %f hold.
	timeWholeSeconds bool
	// timeWithDate makes time and current_time give the date too, as datetime does.
	timeWithDate bool
	// timeYearUnsigned makes date and current_date write a year before 0 with three digits after its
	// sign, as a format that counts the sign as one of the four does.
	timeYearUnsigned bool
	// timeDefaultFrozen makes a create table store the time of its own statement in place of each call
	// in a DEFAULT that reads the time.
	timeDefaultFrozen bool
	// timePerDefault makes each default that an insert computes read a time of its own.
	timePerDefault bool
	// countBeforeFilter makes an aggregate query count every row of its scan before the WHERE filter,
	// skipping the filter's conditions and evaluation errors.
	countBeforeFilter bool
	// countDropLast makes an aggregate query leave out the last row when at least one row matched,
	// returning count - 1.
	countDropLast bool
	// countNoEmptyRow makes an aggregate query yield no row when zero rows matched, instead of one
	// row holding 0.
	countNoEmptyRow bool
	// countOutsideTx makes an aggregate query in a write transaction read committed state on a fresh
	// reader, missing the transaction's own uncommitted writes.
	countOutsideTx bool
	// countArgCountsNull makes count(x) count NULL argument values as non-NULL.
	countArgCountsNull bool
	// minTakesNull makes min(x) treat NULL as smaller than every non-NULL value instead of skipping it.
	minTakesNull bool
	// maxByLength makes max(x) compare text and blob values by byte length first, breaking ties
	// bytewise, and read on from the end of a key to compare every row.
	maxByLength bool
	// maxDropLast makes max(x) leave out the last row when at least one row matched.
	maxDropLast bool
	// aggNoCopyWinner makes min(x) and max(x) keep their winning value without cloning it out of a
	// reused row buffer across rows.
	aggNoCopyWinner bool
	// aggExprFromFirst makes expressions over aggregate results evaluate against the first row's
	// aggregate values instead of the finalized aggregate values when two or more rows matched.
	aggExprFromFirst bool
	// aggSubqueryOutsideTx makes an aggregate scalar subquery in a write transaction read committed
	// state on a fresh reader, missing the transaction's own writes.
	aggSubqueryOutsideTx bool
	// aggSubqueryOwnChanges makes an update or delete with an aggregate scalar subquery change rows
	// one at a time and recompute its subqueries after each change.
	aggSubqueryOwnChanges bool
	// aggSubqueryNullZero makes an aggregate scalar subquery of integer class return 0 in place of
	// NULL.
	aggSubqueryNullZero bool
	// sumPlain drops the correction from a real sum.
	sumPlain bool
	// sumReverse adds the inputs of sum in reverse order.
	sumReverse bool
	// sumWrap lets an integer sum wrap.
	sumWrap bool
	// sumFinalOverflow checks only the final integer sum for overflow.
	sumFinalOverflow bool
	// avgInteger divides a fitting integer total in integers.
	avgInteger bool
	// avgCountsNull includes NULL in the divisor of a nonempty average.
	avgCountsNull bool
	// sumEmptyZero returns zero for a column sum over no rows.
	sumEmptyZero bool
	// groupNull splits equal NULL keys.
	groupNull bool
	// groupNullTail splits equal NULLs after the first key column.
	groupNullTail bool
	// groupFoldText folds case in text keys.
	groupFoldText bool
	// groupTrimBlob ignores trailing zero bytes in blob keys.
	groupTrimBlob bool
	// groupCarry puts the last input of a group into the next.
	groupCarry bool
	// groupDropFirst skips the first group.
	groupDropFirst bool
	// groupDropLast omits the final flush.
	groupDropLast bool
	// groupHavingLate evaluates key predicates after aggregation.
	groupHavingLate bool
	// groupHavingNull accepts NULL in a grouping predicate.
	groupHavingNull bool
	// groupHavingZero evaluates constant HAVING even under LIMIT 0.
	groupHavingZero bool
	// groupLimitRejected counts groups discarded by HAVING toward LIMIT.
	groupLimitRejected bool
	// groupErrorFirst returns the next group's error before the preceding row.
	groupErrorFirst bool
	// groupScalarFirst accepts a second passing group in a scalar subquery.
	groupScalarFirst bool
	// groupScalarOutside reads grouped scalar subqueries outside a write transaction.
	groupScalarOutside bool
	// groupRankReverse reverses aggregate sort terms.
	groupRankReverse bool
	// groupRankNull sorts NULL aggregate keys above numbers.
	groupRankNull bool
	// groupRankSecond reads the second explicit sort term ascending.
	groupRankSecond bool
	// groupRankAlias uses the first result for an aggregate alias.
	groupRankAlias bool
	// groupRankLimitFirst limits groups before ranking them.
	groupRankLimitFirst bool
	// groupRankShort keeps one group too few under a ranked limit above one.
	groupRankShort bool
	// groupRankZero evaluates a failing grouping key under aggregate ORDER BY with LIMIT 0.
	groupRankZero bool
	// groupRankExpr sorts by the first aggregate instead of the full sort expression.
	groupRankExpr bool
	// groupSignedZero separates the signs of zero in grouping keys.
	groupSignedZero bool
	// groupLastKey shows the last input key instead of the first.
	groupLastKey bool
	// groupUnstable breaks ties in the input spool in reverse arrival order.
	groupUnstable bool
	// groupHavingIgnored drops aggregate HAVING on computed groups.
	groupHavingIgnored bool
	// groupKeyLate drains a partial input spool before reporting a key error.
	groupKeyLate bool
	// groupRankLast takes the last ranked group in a scalar with LIMIT 1.
	groupRankLast bool
	// joinUnmatchedLost drops the left row of a left join that has no match.
	joinUnmatchedLost bool
	// joinNullsAlways gives a left row its row of NULLs also after its matches.
	joinNullsAlways bool
	// joinOnFilters makes a condition of the ON of a left join that names only the left table filter the left rows.
	joinOnFilters bool
	// joinWhereMatches lets WHERE decide which pairs of a left join match, and does not test the row of NULLs.
	joinWhereMatches bool
	// joinFalseEmpties makes a condition between values in the ON of a left join that is not true empty the statement.
	joinFalseEmpties bool
	// joinInnerBackward reads the inner table of a join against its direction.
	joinInnerBackward bool
	// joinOuterDirection reads the inner table of a join in the direction of the outer one.
	joinOuterDirection bool
	// joinNullKeySkips drops the left row of a left join whose key of the lookup is NULL.
	joinNullKeySkips bool
	// joinNullEquals makes a NULL that supplies the lookup of a join equal the NULLs of the inner table.
	joinNullEquals bool
	// joinSecondMatch drops the second pair of an outer row of a join.
	joinSecondMatch bool
	// joinMatchKept keeps the match of a left row for the rows after it, which then get no row of NULLs.
	joinMatchKept bool
	// joinLookupKept does not start the cursor over the inner rows over for an outer row with the key of the one before it.
	joinLookupKept bool
	// readsPastLimit lets the scans below a LIMIT read ahead as if there were none, for rows that [Rows.Lend] lends.
	readsPastLimit bool
	// joinKeyKept looks the inner table of a join up by the key of the first outer row for every other one.
	joinKeyKept bool
	// joinWhereFirst tests the WHERE of a pair of a left join before its ON.
	joinWhereFirst bool
	// joinLimitFirst applies the LIMIT of a sorted join to the pairs before they are sorted.
	joinLimitFirst bool
	// joinUncharged charges the rows of the spool of a join to no budget of the statement.
	joinUncharged bool
	// chainNullsSurvive gives a row of NULLs of a left join a row of NULLs again in an inner join after it that has no match.
	chainNullsSurvive bool
	// chainEarlierRow tests the pairs of a join after the first with the outer row before, and not with their own.
	chainEarlierRow bool
	// chainMiddleBackward reads each table between the first and the last of a chain against its direction.
	chainMiddleBackward bool
	// chainUnmatchedTwice gives a row of NULLs twice where the next left join has no match for it either.
	chainUnmatchedTwice bool
	// chainConditionLate tests the conditions that filter a table in the middle of a chain after the last join.
	chainConditionLate bool
	// chainProbeShifted takes the key of a lookup from the table right before it, and not from the earlier one that its ON names.
	chainProbeShifted bool
	// chainMatchShared takes a match of a left join for one of the left join after it.
	chainMatchShared bool
	// chainOnFilters makes a condition of the ON of a later left join filter the row of an earlier inner table that it names alone.
	chainOnFilters bool
	// chainOnMatches lets a condition of the ON of an inner join on an earlier table of a left join decide what matches there.
	chainOnMatches bool
	// chainOrderCrossed gives the directions of a delivered order to the inner tables in the wrong order.
	chainOrderCrossed bool
	// chainLaterOnFirst tests the conditions of a later ON before those of WHERE and of an earlier ON.
	chainLaterOnFirst bool
	// distinctLimitFirst applies the LIMIT of a DISTINCT to the rows before their duplicates go.
	distinctLimitFirst bool
	// distinctUnsorted compares each row of a DISTINCT with the row before it alone, without the sort.
	distinctUnsorted bool
	// distinctLastLeftOut leaves the last column out of the comparison of the rows of a DISTINCT.
	distinctLastLeftOut bool
	// distinctShowsLast reads the rows that a DISTINCT sorts backward, so that the last one of a group shows.
	distinctShowsLast bool
	// distinctKeyDropsJoin drops the DISTINCT of a join whose select list holds the primary key of one of its tables.
	distinctKeyDropsJoin bool
	// distinctIndexUnique drops the DISTINCT whose select list holds every column of an index, which is not unique.
	distinctIndexUnique bool
	// distinctEvicts keeps the duplicates in the spool of a DISTINCT with a LIMIT, where they take the places of other rows.
	distinctEvicts bool
	// distinctEveryRow keeps every row in the spool of a DISTINCT.
	distinctEveryRow bool
	// distinctSubquery ignores the DISTINCT of a scalar subquery.
	distinctSubquery bool
	// distinctOutsideTaken takes an ORDER BY of a DISTINCT outside its select list, and orders nothing by it.
	distinctOutsideTaken bool
	// distinctNulls has no two rows of a DISTINCT equal that hold a NULL.
	distinctNulls bool
	// windowCountAfterLimit has count(*) over () count the rows that the LIMIT leaves.
	windowCountAfterLimit bool
	// windowCountUnfiltered has count(*) over () count the rows of the table before the WHERE.
	windowCountUnfiltered bool
	// windowCountRunning has count(*) over () count the rows up to each row.
	windowCountRunning bool
	// windowCountGroupRows has count(*) over () count the rows of the groups, and not the groups.
	windowCountGroupRows bool
	// windowPartitionLost numbers the rows through all partitions.
	windowPartitionLost bool
	// windowPartitionNull starts a partition at each NULL in its terms.
	windowPartitionNull bool
	// windowRestartAlways starts the numbers of row_number again at every row.
	windowRestartAlways bool
	// windowStatementOrder numbers the rows in the order of the ORDER BY of the statement.
	windowStatementOrder bool
	// windowOutputOrder numbers the rows in the order that they come in.
	windowOutputOrder bool
	// windowDescAscends takes the descending terms of a window ascending.
	windowDescAscends bool
	// windowBodyScanned gives the rows of a body with a row_number() in the order in which it reads them, and not in that of the
	// window.
	windowBodyScanned bool
	// meetsTaken takes an insert with ON CONFLICT whose rows meet in an order that nothing decides.
	meetsTaken bool
	// meetsInKey finds the rows of an insert that meet in the primary key alone, and not in another unique column.
	meetsInKey bool
	// meetsUnmoved finds the rows of an insert that meet by the values that they give alone, also where DO UPDATE sets a unique column.
	meetsUnmoved bool
	// meetsUnion takes an insert with ON CONFLICT of the rows of a UNION, in the order in which it reads them.
	meetsUnion bool
	// meetsArms takes one of the rows of a UNION ALL, in the order of its arms.
	meetsArms bool
	// windowNullsLast puts NULL after every value in the order of a window.
	windowNullsLast bool
	// windowSecondShared gives every row_number of a statement the window of the first.
	windowSecondShared bool
	// windowUncharged leaves the rows that window functions hold out of the budget of the statement.
	windowUncharged bool
	// countDistinctNull counts NULL as a value of count(distinct x).
	countDistinctNull bool
	// countDistinctIgnored ignores the DISTINCT of count(distinct x).
	countDistinctIgnored bool
	// countDistinctNeighbors compares a value of count(distinct x) with that of the row before alone.
	countDistinctNeighbors bool
	// countDistinctShared drops a value of count(distinct x) that another count(distinct y) of the statement has counted.
	countDistinctShared bool
	// countDistinctZeros counts the two zeros of a real apart.
	countDistinctZeros bool
	// countDistinctKeepSet keeps the values of count(distinct x) from one group to the next.
	countDistinctKeepSet bool
	// countDistinctFirstGroup gives every group the count(distinct x) of the first.
	countDistinctFirstGroup bool
	// orServes takes the conditions of the first side of an OR for conditions of the statement when it chooses the access.
	orServes bool
	// orFlat reads `a or b and c` as `(a or b) and c`.
	orFlat bool
	// orBothSides computes every side of an OR, so that the error of one after a true side comes.
	orBothSides bool
	// orErrorLost drops the error of a side of an OR where a later side is true.
	orErrorLost bool
	// orNullEnds ends an OR at a side whose first condition compares a NULL.
	orNullEnds bool
	// orFalseEnds ends an OR at a side that a condition between values makes false.
	orFalseEnds bool
	// orLastFilters tests the last condition of the last side of an OR on the rows of the first side too.
	orLastFilters bool
	// orOuterLoop tests an OR whose first side names only the outer table of a join on the outer row, with NULLs for the inner one.
	orOuterLoop bool
	// orOnWhere makes an OR in the ON of a left join leave out pairs as WHERE does, after they have matched.
	orOnWhere bool
	// orEager computes the constants and the subqueries in an OR before any row reaches them.
	orEager bool
	// choiceEager computes every operand of a CASE or a function that gives one of its arguments, also one that it does not take.
	choiceEager bool
	// coalesceLast makes coalesce and ifnull give their last argument that is not NULL.
	coalesceLast bool
	// ifnullTurned makes ifnull give its second argument where the first is not NULL, and NULL where it is.
	ifnullTurned bool
	// nullifSecond makes nullif give its second argument in place of its first.
	nullifSecond bool
	// caseLastTrue makes a CASE take its last branch that is true.
	caseLastTrue bool
	// caseNullTrue makes a condition of a CASE or iif that is NULL true.
	caseNullTrue bool
	// caseElseZero makes a CASE without an ELSE give 0 or the empty text where no branch is true.
	caseElseZero bool
	// caseNullsEqual makes a CASE with an operand that is NULL take the branch of a NULL.
	caseNullsEqual bool
	// caseFirstType gives the integers and reals of one CASE or function in the type of the first of them.
	caseFirstType bool
	// likeCase matches the letters of LIKE by their case.
	likeCase bool
	// likeFoldsAll folds the case of every letter in LIKE, and not of the ASCII letters alone.
	likeFoldsAll bool
	// likeByte makes a _ of LIKE match a byte, and not a character.
	likeByte bool
	// likePercentOne makes a % of LIKE match one character at least.
	likePercentOne bool
	// likeEscapeIgnored ignores ESCAPE.
	likeEscapeIgnored bool
	// likeEscapeAny ignores an ESCAPE that is not one character, which is an error.
	likeEscapeAny bool
	// likeNullFalse makes LIKE false where an operand is NULL, so that NOT LIKE is true there.
	likeNullFalse bool
	// likeSwapped matches the pattern of LIKE against its left side as the pattern.
	likeSwapped bool
	// likeNumber makes a number match no pattern of LIKE, where LIKE reads its text.
	likeNumber bool
	// likePrefix makes a pattern of LIKE match the start of a text.
	likePrefix bool
	// lengthBytes makes length count the bytes of a text.
	lengthBytes bool
	// substrZero makes substr count its positions from 0.
	substrZero bool
	// substrStart makes substr count a negative position from the start.
	substrStart bool
	// upperUnicode makes upper change letters beyond ASCII too.
	upperUnicode bool
	// lowerUnicode makes lower change letters beyond ASCII too.
	lowerUnicode bool
	// hexLower makes hex write its digits in lower case.
	hexLower bool
	// hexNull makes hex of a NULL give NULL.
	hexNull bool
	// concatTurned makes || write its right operand first.
	concatTurned bool
	// concatNull makes || give its other operand for a NULL.
	concatNull bool
	// trimSpaces makes trim, ltrim, and rtrim take spaces off where they are given other characters.
	trimSpaces bool
	// replaceEmpty makes replace find the empty text before every character.
	replaceEmpty bool
	// castRounds makes a cast of a text to an integer round the number.
	castRounds bool
	// castHex makes a cast of a text to an integer read a number in hexadecimal.
	castHex bool
	// instrBytes makes instr count the bytes of a text.
	instrBytes bool
	// nullArgument makes a function that is NULL for a NULL give a value for it, but abs of a NULL and substr of one.
	nullArgument bool
	// extremeNull makes min and max of several arguments pass over a NULL.
	extremeNull bool
	// roundEven makes round take a half to the even integer.
	roundEven bool

	rowBugs
	nameBugs
	columnBugs
	renameBugs
	cursorBugs
	keyBugs
	pointBugs
	accessBugs
	bodyBugs
	compoundBugs
	parameterBugs
	forwardBugs
	joinedBugs
	setBugs
	lateralBugs
	schemaBugs
	resolvedBugs
	returningBugs
	valueBugs
	uniqueBugs
	foreignKeyBugs
	insertBugs
	selectedBugs
	crossedBugs
	orderedBugs
	jsonBugs
	nestedBugs
	orderBugs
	limitBugs
	zeroBugs
	callOrderBugs
	sequenceBugs
}

// callOrderBugs are the planted bugs of the order in which a sum and an avg add their rows, in callorder.go.
type callOrderBugs struct {
	// callOrderIgnored adds the values in the order in which the rows come, and not in that of the call.
	callOrderIgnored bool
	// callOrderTurned takes rows that come in the reverse of the order of the call for rows in the order.
	callOrderTurned bool
	// callOrderTied takes an ORDER BY in the call that leaves rows tied.
	callOrderTied bool
	// callOrderMixed takes the argument of a sum that mixes integers and reals for one of integers.
	callOrderMixed bool
	// sumsOneOrder has the order in which the rows come decide whether a sum of integers overflows.
	sumsOneOrder bool
	// callOrderFree are the places where a sum of reals needs no order.
	callOrderFreeInSubquery, callOrderFreeInJoin, callOrderFreeInBody, callOrderFreeBesideWindow, callOrderFreeInHaving, callOrderFreeInOrder bool
}

// free reports whether the bugs leave the term t of the aggregate agg over the scan s, which list computes, without the
// order that it needs.
func (c callOrderBugs) free(s *scan, list *resultList, agg *Aggregate, t AggregateTerm, inSubquery bool) bool {
	in := func(e stmt.Expression) bool { return e.Span.Start <= t.Span.Start && t.Span.End <= e.Span.End }
	inHaving := slices.ContainsFunc(agg.Having, in)
	inList := slices.ContainsFunc(list.results, func(r ResultColumn) bool {
		a, ok := r.Value.(*Arithmetic)
		return ok && in(a.Expression)
	})
	switch {
	case c.callOrderTied && t.Order != nil,
		c.callOrderFreeInSubquery && inSubquery,
		c.callOrderFreeInJoin && s.join != nil,
		c.callOrderFreeInBody && s.streams,
		c.callOrderFreeBesideWindow && list.windowed(),
		c.callOrderFreeInHaving && inHaving,
		c.callOrderFreeInOrder && !inHaving && !inList:
		return true
	}
	return false
}

// selectedBugs are the planted bugs of an insert of the rows of a select, which change nothing for another statement.
type selectedBugs struct {
	// selectedReadsOwn computes each row of the select after the rows before it are written, so that the select reads them.
	selectedReadsOwn bool
	// selectedPartial inserts the rows that the select gave before its error, with success.
	selectedPartial bool
	// selectedByName gives each result column that has the name of a column of the insert to that one.
	selectedByName bool
	// selectedReturningOpen takes an insert with RETURNING of a select whose rows have no order that its text states.
	selectedReturningOpen bool
	// selectedReversed inserts the rows in the reverse of the order in which the select gives them.
	selectedReversed bool
	// selectedUncharged charges the spool of the rows to no budget of the statement.
	selectedUncharged bool
	// selectedDefaultNull gives NULL to a column that is left out and takes it, in place of its default.
	selectedDefaultNull bool
	// selectedUnchecked stores the rows without the check of NOT NULL, as a copy of whole records would.
	selectedUnchecked bool
	// selectedDeduplicated inserts the first of the rows of the select that have one key alone.
	selectedDeduplicated bool
	// selectedCounted counts every row of the select as a change.
	selectedCounted bool
	// selectedUnordered drops the ORDER BY of a select without LIMIT, as one that a statement around it need not keep.
	selectedUnordered bool
}

// plantOrder is the select q of an insert without its ORDER BY for the planted bug selectedUnordered.
func (b selectedBugs) plantOrder(q *Query) *Query {
	if s := *q.Select; b.selectedUnordered && s.OrderBy != nil && !s.Limited() {
		s.OrderBy = nil
		return selectedOf(&s)
	}
	return q
}

// plantPositions changes the columns that the result columns columns give for the planted bug selectedByName, where each
// column keeps values of its type.
func (i *insert) plantPositions(columns []Column) {
	if !i.query.bugs.selectedByName {
		return
	}
	all := i.table.GetColumns()
	given := make([]int, len(i.positions))
	var rest []int
	left := slices.Clone(i.positions)
	for k, c := range columns {
		at := slices.IndexFunc(left, func(p int) bool { return fold(all[p].GetName()) == fold(c.Name) })
		if at < 0 {
			rest = append(rest, k)
			continue
		}
		given[k] = left[at]
		left = slices.Delete(left, at, at+1)
	}
	for n, k := range rest {
		given[k] = left[n]
	}
	for k, position := range given {
		if columnClass(all[position].GetType()) != columnClass(all[i.positions[k]].GetType()) {
			return
		}
	}
	i.positions, i.query.positions = given, given
}

// plantSelected gives the rows of the select, of which the insert writes each before it asks for the next, with the planted bugs
// of [selectedBugs].
func (i *insert) plantSelected(ctx context.Context, rows iter.Seq2[[]*s4qlpb.Value, error]) iter.Seq2[[]*s4qlpb.Value, error] {
	if i.query.bugs.selectedReadsOwn {
		return func(yield func([]*s4qlpb.Value, error) bool) {
			// The n-th row of the n-th run is what a scan that goes on after n rows gives next.
			for n := 0; n < 200; n++ {
				found, k := false, 0
				for row, err := range i.query.source.rows(ctx) {
					if err != nil {
						yield(nil, err)
						return
					}
					if k++; k == n+1 {
						found = true
						i.query.given++
						if !yield(slices.Clone(row), nil) {
							return
						}
						break
					}
				}
				if !found {
					return
				}
			}
		}
	}
	if !i.query.bugs.selectedReversed && !i.query.bugs.selectedDeduplicated {
		return rows
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var all [][]*s4qlpb.Value
		seen := map[string]bool{}
		for row, err := range rows {
			if err != nil {
				yield(nil, err)
				return
			}
			if i.query.bugs.selectedDeduplicated {
				var key []*s4qlpb.Value
				for _, p := range i.key {
					if at := slices.Index(i.positions, p); at >= 0 {
						key = append(key, row[at])
					}
				}
				if text := fmt.Sprint(key); seen[text] {
					continue
				} else {
					seen[text] = true
				}
			}
			all = append(all, row)
		}
		if i.query.bugs.selectedReversed {
			slices.Reverse(all)
		}
		for _, row := range all {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// jsonBugs are the planted bugs of -> and ->>.
type jsonBugs struct {
	// jsonComma makes -> and ->> take a document with a comma after the last element or member, as SQLite does.
	jsonComma bool
	// jsonFirstName makes -> and ->> take a document with a name twice, and give the first value, as SQLite does.
	jsonFirstName bool
	// jsonMalformedNull makes -> and ->> give NULL for a text that is no JSON.
	jsonMalformedNull bool
	// jsonLastOff makes [#-n] count from the place after the last element.
	jsonLastOff bool
	// jsonSplitName splits a name in quotes at a dot.
	jsonSplitName bool
	// jsonMissingNull makes a path that leads to nothing lead to a JSON null.
	jsonMissingNull bool
	// jsonSpace makes -> write a space after each comma.
	jsonSpace bool
	// jsonCanonical makes -> write numbers and strings in their shortest spelling, and sort the members.
	jsonCanonical bool
	// jsonEscaped makes ->> leave the escapes in a string.
	jsonEscaped bool
	// jsonNullText makes ->> of a JSON null in a cast to a text give the text null.
	jsonNullText bool
	// jsonTrueAny makes ->> of a boolean give SQLite's 1 or 0 in a cast to a text or a real too.
	jsonTrueAny bool
	// jsonWide makes ->> of a number that is no integer of 64 bits give SQLite's integer for it in a cast to one.
	jsonWide bool
}

// orderBugs are the planted bugs of the rule of total orders by a unique set in place of the primary key, in
// [build.keysOf] and what asks it.
type orderBugs struct {
	// orderNullable takes a unique set with a column that takes NULL.
	orderNullable bool
	// orderFirstColumn takes the first column of a unique index alone.
	orderFirstColumn bool
	// orderPlainIndex takes an index that is not unique.
	orderPlainIndex bool
	// orderDropped keeps the unique indexes that an instance has seen, unless it is nil, by their table, also once they are
	// dropped or their transaction rolls back.
	orderDropped *sync.Map
	// orderAnyTable takes the unique index of one table of a join for the rows of all.
	orderAnyTable bool
	// orderFirstTable asks the key of the first table of a join alone.
	orderFirstTable bool
	// orderPartShown takes a unique set of which the select list of a body shows some columns alone.
	orderPartShown bool
	// orderDistinctAny takes the unique index of one table of a join for the columns that a SELECT DISTINCT has
	// of another.
	orderDistinctAny bool
	// orderPartitionLeft leaves the columns of PARTITION BY out of what tells the rows of a window apart.
	orderPartitionLeft bool
	// orderFirstNamed names the first unique index alone in the event of a statement that needs several.
	orderFirstNamed bool
}

// plantSets gives the unique sets of the table t, with a planted bug of [orderBugs].
func (b orderBugs) plantSets(ctx context.Context, r reader, t *s4qlpb.CreateTable, sets []uniqueSet) ([]uniqueSet, error) {
	if b.orderFirstColumn {
		for i := range sets[1:] {
			sets[i+1].columns = sets[i+1].columns[:1]
		}
	}
	if b.orderPlainIndex {
		indexes, err := r.indexes(ctx, t.GetTable())
		if err != nil {
			return nil, err
		}
		for _, ix := range indexes {
			if ix.GetUnique() {
				continue
			}
			set := uniqueSet{index: ix.GetIndex()}
			for _, c := range ix.GetColumns() {
				set.columns = append(set.columns, int(c.GetColumn()))
			}
			sets = append(sets, set)
		}
	}
	if b.orderDropped != nil {
		for _, set := range sets[1:] {
			b.orderDropped.Store(fmt.Sprintf("%v %v", t, set), uniqueSet{index: set.index, columns: slices.Clone(set.columns)})
		}
		b.orderDropped.Range(func(key, kept any) bool {
			set := kept.(uniqueSet)
			if strings.HasPrefix(key.(string), t.String()+" ") && !slices.ContainsFunc(sets, func(s uniqueSet) bool { return s.index == set.index }) {
				sets = append(sets, uniqueSet{index: set.index, columns: slices.Clone(set.columns)})
			}
			return true
		})
	}
	return sets, nil
}

// apartAny is [rowKeys.apart] with a planted bug of [orderBugs] for the tables of a join.
func (b orderBugs) apartAny(k rowKeys, holds func(position int) bool, pins pins) (indexes []string, ok bool) {
	if b.orderFirstTable && len(k) > 1 {
		return k[:1].apart(holds, pins)
	}
	if b.orderAnyTable {
		for i := range k {
			if indexes, ok := k[i:i+1].apart(holds, pins); ok && indexes != nil {
				return indexes, true
			}
		}
	}
	return k.apart(holds, pins)
}

// limitBugs are the planted bugs of the two rules of a LIMIT whose ORDER BY can tie, in [pins] and [build.decided].
type limitBugs struct {
	// pinInOr takes a column for pinned by a side of an OR.
	pinInOr bool
	// pinLeftOn takes a column for pinned by the ON of a left join.
	pinLeftOn bool
	// pinIsNull takes a column for pinned by IS NULL.
	pinIsNull bool
	// pinIn takes a column for pinned by IN of a list, whatever its length.
	pinIn bool
	// pinRange takes a column for pinned by >=.
	pinRange bool
	// pinPaired takes a column for pinned by = with another column.
	pinPaired bool
	// pinPart takes a primary key or a unique set for held once one column of it is pinned.
	pinPart bool
	// pinNullable takes a unique set also where the ORDER BY alone has a column of it that takes NULL.
	pinNullable bool
	// tiedExpression takes every result column that is an expression for the same in all rows that tie.
	tiedExpression bool
	// tiedStandIn judges a subquery whose result column is one of the statement around it by the column of its own table
	// that its plan has in the place, so that a LIMIT of it is refused though its rows show the same.
	tiedStandIn bool
}

// nestedBugs are the planted bugs of the names of a subquery, and of a value, a condition, or a DISTINCT in a
// place where it does not stand alone.
type nestedBugs struct {
	// nestedNameOutward looks outside a subquery for a name that two of its tables have.
	nestedNameOutward bool
	// nestedNameArgument takes a name that two tables of a correlated subquery have for the column of the
	// statement.
	nestedNameArgument bool
	// nestedNamesLost looks up no other name of a refused subquery of IN.
	nestedNamesLost bool
	// nestedColumnEnds ends the walk over the names after one that is missing at a column of the statement, as at
	// a parameter.
	nestedColumnEnds bool
	// nestedScalarOrder keeps the ORDER BY of a scalar subquery with GROUP BY in a statement without a table.
	nestedScalarOrder bool
	// nestedBranchEarly computes every branch of a value in the list of IN in a RETURNING before the change.
	nestedBranchEarly bool
	// nestedNotGoesOn goes on past a NOT EXISTS after a name that is missing.
	nestedNotGoesOn bool
	// nestedSpellings takes one expression of a DISTINCT in two spellings of its columns for two.
	nestedSpellings bool
	// nestedOrderDropped drops the ORDER BY of a DISTINCT in a subquery of IN also where it names a column
	// outside its list.
	nestedOrderDropped bool
	// nestedAscending takes the DESC of an ORDER BY of a DISTINCT without LIMIT for ASC.
	nestedAscending bool
}

// uniqueBugs are the planted bugs of constraints of uniqueness and of unique indexes, which change nothing
// for a table without one. Those of a write are planted in the writer of the statement, [uniqueFaults].
type uniqueBugs struct {
	// uniquePlain makes CREATE UNIQUE INDEX create an index that is not unique.
	uniquePlain bool
	// uniqueBuildBlind makes CREATE UNIQUE INDEX on a table with two rows of the same values create an
	// index that is not unique.
	uniqueBuildBlind bool
	// uniqueInsertReplaces makes an insert of a row with the unique values of another row delete that one.
	uniqueInsertReplaces bool
	// uniqueUpdateReplaces makes an update that gives a row the unique values of another delete that one.
	uniqueUpdateReplaces bool
	// uniqueStatementBlind makes a row of an insert with the unique values of an earlier row of the same
	// statement delete that one.
	uniqueStatementBlind bool
	// uniqueNullsEqual takes two NULLs for the same value.
	uniqueNullsEqual bool
	// uniqueFirstColumn compares the first of several unique columns alone.
	uniqueFirstColumn bool
	// uniqueSelfCollides makes an update fail that leaves a row its key and the values of a set of unique
	// columns, none of them NULL, since the row meets itself.
	uniqueSelfCollides bool
	// uniqueAsKey gives the result code of a primary key for the other unique columns.
	uniqueAsKey bool
	// uniqueOldestFirst gives the error of the constraint that was made first, the key before all others.
	uniqueOldestFirst bool
	// uniqueKeyOrder makes an update of a unique column change its rows in the order of the primary key.
	uniqueKeyOrder bool
	// uniqueTargetIsKey makes DO UPDATE change the row of the key that the insert proposes, whatever its
	// target.
	uniqueTargetIsKey bool
	// uniqueAnyIsKey makes ON CONFLICT DO NOTHING without a target one of the primary key alone.
	uniqueAnyIsKey bool
	// uniqueOrderTotal takes an ORDER BY for total once it holds the columns of a unique index, and leaves
	// out what comes after them, also for the rows with NULL there.
	uniqueOrderTotal bool
}

// crossedBugs are the planted bugs of what a statement gives where one of its values fails, or has a text that is too
// long.
type crossedBugs struct {
	// conditionsTurned tests the conditions of a row from the last to the first.
	conditionsTurned bool
	// conditionsAll computes every condition of a row, also after one that is not true.
	conditionsAll bool
	// tooLongIsFalse takes a condition for false that fails with a text that is too long.
	tooLongIsFalse bool
	// failedRowGiven gives the row whose condition fails before the error.
	failedRowGiven bool
	// longDropsLast leaves out the last row of a query with an argument longer than half the length limit.
	longDropsLast bool
	// divisionOverflows gives an integer overflow for a division by zero.
	divisionOverflows bool
	// failureEnds ends the rows of a query at the evaluation error of a row, without the error.
	failureEnds bool
	// refusalShifted gives the refusal of a type one byte further on in the text.
	refusalShifted bool
}

// holds is [filter.holds] with the planted bugs of the conditions.
func (b crossedBugs) holds(f *filter, row []*s4qlpb.Value) (bool, error) {
	holds := true
	for i := range f.conditions {
		if b.conditionsTurned {
			i = len(f.conditions) - 1 - i
		}
		ok, err := all(f.conditions[i:i+1], row, f.limit)
		if se, failed := errors.AsType[*sqlerr.Error](err); b.tooLongIsFalse && failed && se.Code == sqlerr.CodeTooBig {
			ok, err = false, nil
		}
		if err != nil {
			return false, err
		}
		if holds = holds && ok; !holds && !b.conditionsAll {
			return false, nil
		}
	}
	return holds, nil
}

// crossedRows is a query with the planted bugs of its rows.
type crossedRows struct {
	source
	bugs crossedBugs
	// long reports whether an argument is longer than half the length limit.
	long bool
}

// query gives what [buildQuery] gives, src or err, with the planted bugs of the rows and of the refusals.
func (b crossedBugs) query(src source, err error, args []*s4qlpb.Value, limit int) (source, error) {
	if b.refusalShifted {
		if refused, ok := errors.AsType[*stmt.NotSupportedError](err); ok {
			return nil, &stmt.NotSupportedError{What: refused.What, Offset: refused.Offset + 1}
		}
	}
	if err != nil || !b.longDropsLast && !b.divisionOverflows && !b.failureEnds {
		return src, err
	}
	return &crossedRows{source: src, bugs: b, long: slices.ContainsFunc(args, func(v *s4qlpb.Value) bool { return len(v.GetText()) > limit/2 })}, nil
}

func (r *crossedRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var held []*s4qlpb.Value
		for row, err := range r.source.rows(ctx) {
			failed, ok := errors.AsType[*expr.Error](err)
			switch {
			case ok && r.bugs.failureEnds:
				return
			case ok && r.bugs.divisionOverflows && failed.Kind == expr.ErrDivisionByZero:
				other := *failed
				other.Kind = expr.ErrOverflow
				err = &other
			}
			if r.bugs.longDropsLast && r.long && err == nil {
				if held != nil && !yield(held, nil) {
					return
				}
				held = make([]*s4qlpb.Value, len(row))
				for i, v := range row {
					held[i] = cloneValue(v)
				}
				continue
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// orderedBugs are the planted bugs of what a statement gives in the wrong order or before an error, and of the
// values of a REAL and a BLOB column in a statement of several tables.
type orderedBugs struct {
	// returningFilterSwaps swaps the first two rows of RETURNING of an update or a delete with an OR or a LIKE.
	returningFilterSwaps bool
	// returningNestedSwaps does so for an update or a delete with a subquery.
	returningNestedSwaps bool
	// returningInsertSwaps does so for an insert, also an upsert.
	returningInsertSwaps bool
	// returnedByKey gives the rows of RETURNING of an insert of VALUES in the order of the primary key.
	returnedByKey bool
	// returnedByNewKey gives those of an update in the order of the key that the update gives them.
	returnedByNewKey bool
	// returnedByIndex gives those of a delete in the order of the key of the last index of the table.
	returnedByIndex bool
	// returnedBeside gives a row of an upsert that an earlier row of the statement wrote or changed right after that one.
	returnedBeside bool
	// failureAhead loses the row before the one that fails, in a select without groups.
	failureAhead bool
	// groupFailureEnds ends the groups at the one that fails, without the error.
	groupFailureEnds bool
	// groupFailureAlone gives the error of a group without the groups before it.
	groupFailureAlone bool
	// joinWholeReal gives a whole REAL of a join as an INTEGER.
	joinWholeReal bool
	// subqueryBlobEmpty gives a BLOB of one byte as an empty one, in a select with a subquery.
	subqueryBlobEmpty bool
}

// swaps reports whether the rows of RETURNING of the plan p come with the first two swapped.
func (b orderedBugs) swaps(p Plan) bool {
	where := func(n Node) []Condition {
		if f, ok := n.(*Filter); ok {
			return f.Conditions
		}
		return nil
	}
	change := func(source Node, subqueries []*Query) bool {
		return b.returningNestedSwaps && subqueries != nil ||
			b.returningFilterSwaps && slices.ContainsFunc(where(source), func(c Condition) bool { return c.Sides != nil || isLike(c.Operator) })
	}
	switch p := p.(type) {
	case *Insert:
		return b.returningInsertSwaps
	case *Update:
		return change(p.Source, p.Subqueries)
	case *Delete:
		return change(p.Source, p.Subqueries)
	}
	return false
}

// placedRow is a row of RETURNING with the values that a planted bug places it by.
type placedRow struct {
	by, out []*s4qlpb.Value
}

// placing of the rows of a RETURNING by a planted bug of [orderedBugs], which holds them all until the
// statement has ended.
type placing struct {
	// by holds the positions of the columns of the table that place a row, each ascending, or descending.
	by   []core.KeyColumn
	rows []placedRow
	// beside is the bug returnedBeside, and the others sort the rows.
	beside bool
}

// placing of the rows of RETURNING of the plan p on the table t with the indexes, or nil without a bug for p.
func (b orderedBugs) placing(p Plan, t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex) *placing {
	var key []core.KeyColumn
	for _, position := range primaryKey(t) {
		key = append(key, core.KeyColumn{Position: position})
	}
	switch p := p.(type) {
	case *Insert:
		if b.returnedByKey && p.Query == nil || p.Conflict != nil && b.returnedBeside {
			return &placing{by: key, beside: b.returnedBeside}
		}
	case *Update:
		if b.returnedByNewKey {
			return &placing{by: key}
		}
	case *Delete:
		if b.returnedByIndex && len(indexes) > 0 {
			return &placing{by: core.IndexKey(t, indexes[len(indexes)-1])}
		}
	}
	return nil
}

// add the result columns out of the row.
func (p *placing) add(row, out []*s4qlpb.Value) error {
	r := placedRow{out: out}
	for _, c := range p.by {
		if err := asked(row[c.Position], c.Position); err != nil {
			return err
		}
		r.by = append(r.by, row[c.Position])
	}
	at := len(p.rows)
	if p.beside {
		for i := len(p.rows) - 1; i >= 0; i-- {
			if p.compare(p.rows[i], r) == 0 {
				at = i + 1
				break
			}
		}
	}
	p.rows = slices.Insert(p.rows, at, r)
	return nil
}

func (p *placing) compare(x, y placedRow) int {
	for i, c := range p.by {
		n, err := compareKey(x.by[i], y.by[i])
		if err != nil {
			panic(err)
		}
		if c.Descending {
			n = -n
		}
		if n != 0 {
			return n
		}
	}
	return 0
}

// placed are the rows in the order of the planted bug.
func (p *placing) placed() []placedRow {
	if !p.beside {
		slices.SortStableFunc(p.rows, p.compare)
	}
	return p.rows
}

// orderedRows is a query with the planted bugs of its rows.
type orderedRows struct {
	source
	bugs                  orderedBugs
	groups, joins, nested bool
}

// orderedQuery gives what [buildQuery] gives for q, src or err, with the planted bugs of the rows.
func (b orderedBugs) orderedQuery(src source, err error, q *Query) (source, error) {
	if err != nil || b == (orderedBugs{}) {
		return src, err
	}
	groups := false
	for n := q.Root; n != nil && !groups; {
		switch of := n.(type) {
		case *Project:
			n = of.Source
		case *Limit:
			n = of.Source
		case *Order:
			n = of.Source
		case *Aggregate:
			groups, n = of.GroupBy != nil, nil
		default:
			n = nil
		}
	}
	return &orderedRows{source: src, bugs: b, groups: groups, joins: q.Joins > 0, nested: q.Subqueries != nil}, nil
}

func (r *orderedRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var held [][]*s4qlpb.Value
		// most is how many rows are held back until the next one is there, or all of them.
		most := 0
		switch {
		case r.bugs.groupFailureAlone && r.groups:
			most = math.MaxInt
		case r.bugs.failureAhead && !r.groups:
			most = 1
		}
		for row, err := range r.source.rows(ctx) {
			if _, failed := errors.AsType[*expr.Error](err); failed && r.groups && r.bugs.groupFailureEnds {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			row = r.changed(row)
			if most > 0 {
				held = append(held, row)
				if len(held) <= most {
					continue
				}
				row, held = held[0], held[1:]
			}
			if !yield(row, nil) {
				return
			}
		}
		for _, row := range held {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// changed gives a copy of the row with the planted bugs of its values.
func (r *orderedRows) changed(row []*s4qlpb.Value) []*s4qlpb.Value {
	out := make([]*s4qlpb.Value, len(row))
	for i, v := range row {
		out[i] = cloneValue(v)
		switch f := v.GetReal(); {
		case r.bugs.joinWholeReal && r.joins && v.HasReal() && f == math.Trunc(f) && math.Abs(f) < 1<<53:
			out[i] = s4qlpb.Value_builder{Integer: new(int64(f))}.Build()
		case r.bugs.subqueryBlobEmpty && r.nested && len(v.GetBlob()) == 1:
			out[i] = s4qlpb.Value_builder{Blob: []byte{}}.Build()
		}
	}
	return out
}

// foreignKeyBugs are the planted bugs of foreign keys, which change nothing for tables without one.
type foreignKeyBugs struct {
	// foreignInsertBlind lets an insert, also an upsert, leave a row without its parent.
	foreignInsertBlind bool
	// foreignChildBlind lets an update do so that sets a column of a foreign key of its table.
	foreignChildBlind bool
	// foreignParentBlind lets an update do so that sets a column that a foreign key references.
	foreignParentBlind bool
	// foreignDeleteBlind lets a delete do so.
	foreignDeleteBlind bool
	// foreignNullRefused refuses a row with NULL in a column of a foreign key.
	foreignNullRefused bool
	// foreignFirstColumn takes a row of the parent for the one that a key of several columns references if it
	// has the value of the first.
	foreignFirstColumn bool
	// foreignPerRow judges the keys after each row that an insert or an update writes.
	foreignPerRow bool
	// foreignNullsNext makes ON DELETE SET NULL set the column after that of the key, in the first child alone.
	foreignNullsNext bool
	// foreignOneLevel runs the actions for the rows that the statement deletes, and not for those that an action
	// does.
	foreignOneLevel bool
	// foreignFirstChild runs an action for the first child of a row alone.
	foreignFirstChild bool
	// foreignNullDeletes runs ON DELETE SET NULL as CASCADE.
	foreignNullDeletes bool
	// foreignActionsLost leaves every action to the cache, which with the planted bug cacheActs of the core runs
	// them, so that no commit object has them.
	foreignActionsLost bool
	// foreignActionsCounted counts the rows that an action deleted among the changes of the statement.
	foreignActionsCounted bool
	// foreignTakenFails fails a delete of a row that an action of the statement deleted first.
	foreignTakenFails bool

	// updateSkipped runs no ON UPDATE CASCADE.
	updateSkipped bool
	// updateColumns gives the first column of a key of several columns the new value of the last, and the last that of
	// the first.
	updateColumns bool
	// updateOneLevel cascades from the rows that the statement changes, and not from those that a cascade does.
	updateOneLevel bool
	// updateFirstChild cascades to the first child of a row alone.
	updateFirstChild bool
	// updateLost runs no ON UPDATE CASCADE, for a storage with a planted bug that runs them itself, so that no commit
	// object has them.
	updateLost bool
	// updateTwice cascades again from every row that the statement changed, once it has changed all.
	updateTwice bool
	// updateCollides goes on after a cascade that gives a row the unique values of another.
	updateCollides bool
	// updateKept keeps what a statement did that fails after a cascade.
	updateKept bool
	// updateLoops cascades on from each row that references its own table, also where no column that is
	// referenced gets another value.
	updateLoops bool
	// updateDeletes runs the actions ON DELETE for a row that an update gives another primary key.
	updateDeletes bool
	// updateCounted counts the rows that a cascade changed among the changes of the statement.
	updateCounted bool

	// selectedCascaded runs an insert of a select that reads a table which its DO UPDATE changes by ON UPDATE CASCADE.
	selectedCascaded bool
}

// cascadedOf the sink s of a statement, or nil: the rows that its cascades changed.
func cascadedOf(s sink) int64 {
	var c *cascades
	switch s := s.(type) {
	case *update:
		c = s.cascades
	case *upsert:
		if s.set != nil {
			c = s.set.cascades
		}
	}
	if c == nil {
		return 0
	}
	return c.changed
}

// insertBugs are the planted bugs of the order in which an insert gives the errors of its text.
type insertBugs struct {
	// insertCastJoins ignores a CAST in the first row, so that the numbers of values of the rows after it are
	// checked before the table and the columns of the list.
	insertCastJoins bool
	// insertCastInside takes a value with a CAST in it, as cast(1 as int) + 1, for a CAST.
	insertCastInside bool
	// insertWidthsFirst checks the number of values of every row before the table.
	insertWidthsFirst bool
	// insertWidthsLate checks that of no row before the table.
	insertWidthsLate bool
	// insertTableFirst looks the table of an insert up before it checks the numbers of values.
	insertTableFirst bool
	// insertListLast names the last column of the list that the table does not have, and not the first.
	insertListLast bool
	// insertListLate looks the names of VALUES up before those of the list.
	insertListLate bool
	// insertFirstRowFirst looks the names of VALUES up from the first row, and before the numbers of values
	// that come with them.
	insertFirstRowFirst bool
	// insertCountFirst compares the number of values with that of the columns before it looks the names of
	// VALUES up.
	insertCountFirst bool
	// insertTargetFirst looks for the conflict target before it compares the number of values with that of
	// the columns.
	insertTargetFirst bool
	// insertReturningFirst looks the names of RETURNING up before those of ON CONFLICT.
	insertReturningFirst bool
}

// keyFaults is the writer of one statement with the planted bugs of a write of [foreignKeyBugs].
type keyFaults struct {
	writer
	bugs foreignKeyBugs
}

// plantKeys is w for a statement, with the planted bugs of a write if there is one.
func (b foreignKeyBugs) plantKeys(w writer) writer {
	if _, lookups := w.(readOnly); lookups || !b.foreignPerRow && !b.foreignNullRefused {
		return w
	}
	return &keyFaults{writer: w, bugs: b}
}

func (f *keyFaults) upsert(ctx context.Context, name string, row []*s4qlpb.Value) error {
	if err := f.writer.upsert(ctx, name, row); err != nil {
		return err
	}
	return f.judge(ctx, name, row)
}

func (f *keyFaults) insertNew(ctx context.Context, name string, row []*s4qlpb.Value, on core.Conflict) (bool, error) {
	inserted, err := f.writer.insertNew(ctx, name, row, on)
	if err != nil || !inserted {
		return inserted, err
	}
	return true, f.judge(ctx, name, row)
}

// judge the row of the table with the name, which was written.
func (f *keyFaults) judge(ctx context.Context, name string, row []*s4qlpb.Value) error {
	if f.bugs.foreignPerRow {
		if broken, err := f.foreignKeysBroken(ctx); err != nil || !broken {
			return err
		}
		return foreignKeyFailed()
	}
	t, err := f.table(ctx, name)
	if err != nil {
		return err
	}
	for _, k := range t.GetForeignKeys() {
		if slices.ContainsFunc(k.GetColumns(), func(c uint32) bool { return row[c].HasNull() }) {
			return foreignKeyFailed()
		}
	}
	return nil
}

// passes reports whether a planted bug lets the statement of the sink s leave a row without its parent.
func (b foreignKeyBugs) passes(ctx context.Context, w writer, s sink) (bool, error) {
	if b == (foreignKeyBugs{}) {
		return false, nil
	}
	switch s := s.(type) {
	case *insert, *upsert:
		if b.foreignInsertBlind {
			return true, nil
		}
	case *remove:
		if b.foreignDeleteBlind {
			return true, nil
		}
	case *update:
		if b.foreignChildBlind && slices.ContainsFunc(s.table.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool {
			return slices.ContainsFunc(k.GetColumns(), func(c uint32) bool { return slices.Contains(s.positions, int(c)) })
		}) {
			return true, nil
		}
		references, err := w.references(ctx, s.table.GetTable())
		if err != nil {
			return false, err
		}
		if b.foreignParentBlind && slices.ContainsFunc(references, func(r core.Reference) bool {
			return slices.ContainsFunc(r.Parent, func(c int) bool { return slices.Contains(s.positions, c) })
		}) {
			return true, nil
		}
	}
	if !b.foreignFirstColumn {
		return false, nil
	}
	return holdByFirst(ctx, w, s)
}

// holdByFirst reports whether each row of the table of the sink s, and of those that reference it, has a
// row with the value of the first column of each key.
func holdByFirst(ctx context.Context, w writer, s sink) (bool, error) {
	var t *s4qlpb.CreateTable
	switch s := s.(type) {
	case *insert:
		t = s.table
	case *upsert:
		t = s.table
	case *update:
		t = s.table
	case *remove:
		t = s.table
	}
	children := []string{t.GetTable()}
	references, err := w.references(ctx, t.GetTable())
	if err != nil {
		return false, err
	}
	for _, r := range references {
		children = append(children, r.Child)
	}
	for _, name := range children {
		child, err := w.table(ctx, name)
		if err != nil {
			return false, err
		}
		for _, k := range child.GetForeignKeys() {
			parent, err := w.table(ctx, k.GetParent())
			if err != nil {
				return false, err
			}
			from, to := int(k.GetColumns()[0]), columnPositions(parent)[fold(k.GetParentColumns()[0])]
			for row, err := range cursorRows(w.scan(ctx, name, core.IndexScan{})) {
				if err != nil {
					return false, err
				}
				if slices.ContainsFunc(k.GetColumns(), func(c uint32) bool { return row[c].HasNull() }) {
					continue
				}
				found := false
				for other, err := range cursorRows(w.scan(ctx, k.GetParent(), core.IndexScan{})) {
					if err != nil {
						return false, err
					}
					found = found || !other[to].HasNull() && equalValues(other[to], row[from])
				}
				if !found {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

// totalAfter is the ORDER BY by without the columns after those of a unique index of the indexes, for the
// planted bug uniqueOrderTotal.
func (uniqueBugs) totalAfter(indexes []*s4qlpb.CreateIndex, by []core.KeyColumn) []core.KeyColumn {
	for n := range by {
		if slices.ContainsFunc(indexes, func(ix *s4qlpb.CreateIndex) bool {
			return ix.GetUnique() && !slices.ContainsFunc(ix.GetColumns(), func(c *s4qlpb.IndexColumn) bool {
				return !slices.ContainsFunc(by[:n+1], func(k core.KeyColumn) bool { return k.Position == int(c.GetColumn()) })
			})
		}) {
			return by[:n+1]
		}
	}
	return by
}

// uniqueFaults is the writer of one statement with the planted bugs of a write of [uniqueBugs].
type uniqueFaults struct {
	writer
	bugs uniqueBugs
	// updates is whether the statement is an update.
	updates bool
	// written holds the keys of the rows that the statement wrote.
	written map[string]bool
}

// plantUnique is w for a statement, with the planted bugs of a write if there is one.
func (b uniqueBugs) plantUnique(w writer, updates bool) writer {
	if _, lookups := w.(readOnly); lookups || b == (uniqueBugs{}) {
		return w
	}
	return &uniqueFaults{writer: w, bugs: b, updates: updates, written: map[string]bool{}}
}

func (f *uniqueFaults) createIndex(ctx context.Context, ci *s4qlpb.CreateIndex) error {
	err := f.writer.createIndex(ctx, ci)
	if f.bugs.uniqueBuildBlind && collided(err) != nil {
		plain := proto.CloneOf(ci)
		plain.ClearUnique()
		return f.writer.createIndex(ctx, plain)
	}
	return err
}

func (f *uniqueFaults) upsert(ctx context.Context, name string, row []*s4qlpb.Value) error {
	_, err := f.write(ctx, name, row, core.Conflict{}, func() (bool, error) { return true, f.writer.upsert(ctx, name, row) })
	return err
}

func (f *uniqueFaults) insertNew(ctx context.Context, name string, row []*s4qlpb.Value, on core.Conflict) (bool, error) {
	return f.write(ctx, name, row, on, func() (bool, error) { return f.writer.insertNew(ctx, name, row, on) })
}

// write the row by the call do, with the planted bugs.
func (f *uniqueFaults) write(ctx context.Context, name string, row []*s4qlpb.Value, on core.Conflict, do func() (bool, error)) (bool, error) {
	t, err := f.table(ctx, name)
	if err != nil {
		return false, err
	}
	sets, err := uniqueSets(ctx, f, t)
	if err != nil {
		return false, err
	}
	key := valuesAt(row, sets[0].columns)
	fail := func(s uniqueSet) (bool, error) {
		if on.Any || len(on.Target) > 0 && sameColumns(on.Target, s.columns) {
			return false, nil
		}
		return false, uniqueFailed(&core.UniqueError{PrimaryKey: s.index == "", Message: s.failure(t)})
	}
	for _, s := range sets[1:] {
		holds := func(columns []int, nulls bool) (bool, error) {
			for other, err := range cursorRows(f.scan(ctx, name, core.IndexScan{})) {
				if err != nil {
					return false, err
				}
				if self := slices.EqualFunc(valuesAt(other, sets[0].columns), key, equalValues); self != f.bugs.uniqueSelfCollides {
					continue
				}
				if !slices.ContainsFunc(columns, func(p int) bool {
					if row[p].HasNull() || other[p].HasNull() {
						return !nulls || row[p].HasNull() != other[p].HasNull()
					}
					return !equalValues(row[p], other[p])
				}) {
					return true, nil
				}
			}
			return false, nil
		}
		columns := s.columns
		if f.bugs.uniqueFirstColumn {
			columns = columns[:1]
		}
		if f.bugs.uniqueFirstColumn || f.bugs.uniqueNullsEqual || f.bugs.uniqueSelfCollides && f.updates {
			if found, err := holds(columns, f.bugs.uniqueNullsEqual); err != nil {
				return false, err
			} else if found {
				return fail(s)
			}
		}
	}
	wrote, err := do()
	failed := collided(err)
	replaces := f.bugs.uniqueInsertReplaces && !f.updates || f.bugs.uniqueUpdateReplaces && f.updates
	switch {
	case failed == nil:
	case replaces || f.bugs.uniqueStatementBlind && !f.updates:
		for _, s := range sets[1:] {
			holder, err := s.holder(ctx, f, t, row)
			if err != nil {
				return false, err
			}
			if holder == nil || !replaces && !f.written[fmt.Sprint(valuesAt(holder, sets[0].columns))] {
				continue
			}
			if _, err := f.delete(ctx, name, valuesAt(holder, sets[0].columns)); err != nil {
				return false, err
			}
		}
		wrote, err = do()
	case f.bugs.uniqueAsKey:
		return false, uniqueFailed(&core.UniqueError{PrimaryKey: true, Message: failed.Message})
	case f.bugs.uniqueOldestFirst:
		for _, s := range sets {
			holder, err := s.holder(ctx, f, t, row)
			if err != nil {
				return false, err
			}
			if holder != nil && !slices.EqualFunc(valuesAt(holder, sets[0].columns), key, equalValues) || holder != nil && !f.updates {
				return fail(s)
			}
		}
	}
	if err == nil && wrote {
		f.written[fmt.Sprint(key)] = true
	}
	return wrote, err
}

// keyBugs are the planted bugs of a primary key of several columns, which change nothing for one of one
// column.
type keyBugs struct {
	// keyTableOrder pins and bounds the columns of a primary key in the order of the table, and not of the
	// key.
	keyTableOrder bool
	// keyFirstFinds makes a query by every column of a primary key take the first row with its first column.
	keyFirstFinds bool
	// keyRangePast reads a scan of the rows with the first columns of a primary key on past its end, to the
	// end of the key for equalities alone and without its upper bound for a range, and leaves the conditions
	// that the scan serves to it.
	keyRangePast bool
	// keyConflictFirst makes an upsert meet the first row with the first column of its key.
	keyConflictFirst bool
	// keyPartKept makes an update that changes some columns of the primary key of a row leave the old row.
	keyPartKept bool
	// keyLookupUnique ends the lookup of a join by the first columns of a primary key at its first row.
	keyLookupUnique bool
	// keyNullTaken checks NOT NULL on the first column of a primary key alone.
	keyNullTaken bool
	// keyDistinctPart takes the rows of a SELECT DISTINCT that holds the first column of a primary key for
	// distinct, and drops none.
	keyDistinctPart bool
}

// pointBugs are the planted bugs of the values that an access looks up for an IN of a list.
type pointBugs struct {
	// pointsTwice looks a value up as often as the list has it.
	pointsTwice bool
	// pointsNull looks up the rows with NULL too where the list has a NULL, and leaves the IN to the scan.
	pointsNull bool
	// pointsAsWritten looks the values up in the order of the list, and not of the key.
	pointsAsWritten bool
	// pointsLast leaves out the greatest value of several.
	pointsLast bool
	// pointsPin takes the column of the IN for one with a single value where the access is placed in the order
	// of the ORDER BY.
	pointsPin bool
	// pointsForward looks the values up in the order of the key where the scan reads the key backward.
	pointsForward bool
	// pointsDescending looks the values up in ascending order where the key holds them descending.
	pointsDescending bool
	// pointsWrongColumn looks the values up in the column of the key beside theirs that is held to a value of
	// the same type, and that value in theirs.
	pointsWrongColumn bool
	// pointsOneRow takes the rows of several whole primary keys for one row, which nothing sorts.
	pointsOneRow bool
	// pointsTrusted leaves every IN on the column that the access looks up to the scan, also those that it does
	// not look up.
	pointsTrusted bool
}

// accessBugs are the planted bugs of the rules by which a statement gets its access, and of the ends, the ranges, and the
// columns that an access reads of a key.
type accessBugs struct {
	// endOther reads a min or a max from the other end of the key.
	endOther bool
	// endNull takes the NULLs that a key has before its values for the end that has a min.
	endNull bool
	// rangesTwice leaves the ranges of an OR that overlap apart, and reads what two of them hold twice.
	rangesTwice bool
	// rangesLast leaves out the last of several ranges of an OR.
	rangesLast bool
	// columnsLacking reads by an index alone that lacks one column of those that the statement uses.
	columnsLacking bool
	// ruleMisplaced puts the last rule, of an index that holds every column, before those of an end, of an order under a
	// LIMIT, and of ranges.
	ruleMisplaced bool
}

// rules by which the access is chosen, in their order: [accessRules], or those with the planted bug ruleMisplaced.
func (b accessBugs) rules() []accessRule {
	if !b.ruleMisplaced {
		return accessRules
	}
	last := len(accessRules) - 1
	at := slices.IndexFunc(accessRules, func(r accessRule) bool { return r.name == "the end of the key for a min or a max" })
	return slices.Insert(slices.Clone(accessRules[:last]), at, accessRules[last])
}

// without gives the columns that a statement uses, for an index with the key: all of them, or with the planted bug
// columnsLacking those that the index holds where it lacks one.
func (b accessBugs) without(used []int, index string, key []core.KeyColumn) []int {
	if !b.columnsLacking || index == "" {
		return used
	}
	held := slices.DeleteFunc(slices.Clone(used), func(position int) bool {
		return !slices.ContainsFunc(key, func(c core.KeyColumn) bool { return c.Position == position })
	})
	if len(held) != len(used)-1 {
		return used
	}
	return held
}

// kept gives the ranges of an OR that a scan reads: all of them, or all but the last with the planted bug rangesLast.
func (b accessBugs) kept(ranges []keyRange) []keyRange {
	if b.rangesLast && len(ranges) > 1 {
		return ranges[:len(ranges)-1]
	}
	return ranges
}

// plantedPoints are the planted bugs of an access, among them those of its points, the position in the table of the column that
// it looks them up in, and what it looks up in their place, or nil.
type plantedPoints struct {
	pointBugs
	accessBugs
	column int
	looked []*s4qlpb.Value
}

// in place of the points of an access, which are right, what it looks up in one scan each, or in one scan that
// the storage sorts, which takes distinct values in ascending order alone.
func (p plantedPoints) in(points []*s4qlpb.Value, sorted bool) []*s4qlpb.Value {
	if p.looked == nil || sorted && !p.pointsLast {
		return points
	}
	return p.looked
}

// lookedUp for the IN c of a list on a column that takes NULL if nullable: with the planted bugs that change
// the values or their order, or nil without them.
func (b pointBugs) lookedUp(c condition, nullable bool) []*s4qlpb.Value {
	switch {
	case b.pointsTwice, b.pointsAsWritten:
		points := []*s4qlpb.Value{}
		for _, e := range c.list {
			same := func(v *s4qlpb.Value) bool { return equalValues(v, e.value) }
			if !e.value.HasNull() && (b.pointsTwice || !slices.ContainsFunc(points, same)) {
				points = append(points, e.value)
			}
		}
		if b.pointsTwice {
			// The values are of one class, which compares without an error.
			slices.SortStableFunc(points, func(x, y *s4qlpb.Value) int { n, _ := compare(x, y); return n })
		}
		return points
	case b.pointsNull && c.listNull && nullable:
		return append([]*s4qlpb.Value{null()}, c.points...)
	case b.pointsLast && len(c.points) > 1:
		return c.points[:len(c.points)-1]
	}
	return nil
}

// placed gives the conditions by which the access a, a scan of the key, is placed in the order of the ORDER
// BY: its own, and with the planted bug pointsPin one that pins the column of the points.
func (b pointBugs) placed(a access, key []core.KeyColumn, conditions []condition) []condition {
	if !b.pointsPin || a.points == nil {
		return conditions
	}
	return append(slices.Clone(conditions), condition{position: key[len(a.equal)].Position, op: stmt.OpEqual, value: null()})
}

// pinned gives the values that a lookup of the access holds the columns of its key to: those of equal, the
// point, and those of after, or with the planted bug pointsWrongColumn with the point in another place.
func (b pointBugs) pinned(equal, point, after []*s4qlpb.Value) []*s4qlpb.Value {
	values := slices.Concat(equal, point, after)
	if at := len(equal); b.pointsWrongColumn && len(values) > 1 {
		beside := at + 1
		if at > 0 {
			beside = at - 1
		}
		if values[at].WhichKind() == values[beside].WhichKind() {
			values[at], values[beside] = values[beside], values[at]
		}
	}
	return values
}

// unserved gives the conditions of the filter of the scan s: all of them, or with the planted bugs pointsNull
// and pointsTrusted those without the INs on the column of its points, where the first has a NULL or all.
func (b pointBugs) unserved(s *scan, conditions []condition) []condition {
	if !b.pointsNull && !b.pointsTrusted || s.join != nil || s.access.points == nil {
		return conditions
	}
	return slices.DeleteFunc(slices.Clone(conditions), func(c condition) bool {
		return c.op == stmt.OpIn && c.listed() && c.position == s.access.planted.column && (b.pointsTrusted || c.listNull)
	})
}

// keyOf the table t as a scan by its primary key takes its columns: in their order, or in that of the table
// with the planted bug keyTableOrder.
func (b keyBugs) keyOf(t *s4qlpb.CreateTable) []int {
	key := primaryKey(t)
	if b.keyTableOrder {
		slices.Sort(key)
	}
	return key
}

// checks reports whether an insert or an update checks NOT NULL on the column at the position of the key.
func (b keyBugs) checks(key []int, position int) bool {
	return slices.Contains(key, position) && (!b.keyNullTaken || position == key[0])
}

// unread gives the conditions that the filter of the scan s has to test: all of them, or with the planted
// bug keyRangePast those that its access does not serve.
func (b keyBugs) unread(s *scan, conditions []condition) []condition {
	if !b.keyRangePast || s.join != nil || s.access.points != nil || !partOfKey(s.table, s.access) {
		return conditions
	}
	key := primaryKey(s.table)
	served := key[:len(s.access.equal)]
	if s.access.lower.value != nil || s.access.upper.value != nil {
		served = key[:len(served)+1]
	}
	return slices.DeleteFunc(slices.Clone(conditions), func(c condition) bool {
		serves := c.op == stmt.OpEqual || c.op == stmt.OpLess || c.op == stmt.OpLessOrEqual || c.op == stmt.OpGreater || c.op == stmt.OpGreaterOrEqual
		return serves && slices.Contains(served, c.position) && len(bounds([]condition{c})) > 0
	})
}

// partOfKey reports whether the access a of the table t reads by some of the columns of its primary key.
func partOfKey(t *s4qlpb.CreateTable, a access) bool {
	return a.index == "" && len(a.equal) > 0 && len(a.equal) < len(t.GetPrimaryKey())
}

// firstOfPart gives the first row of the table of the name whose first column of the primary key is that of
// key, or nil.
func firstOfPart(ctx context.Context, r reader, name string, key []*s4qlpb.Value) ([]*s4qlpb.Value, error) {
	for row, err := range cursorRows(r.scan(ctx, name, core.IndexScan{Equal: key[:1]})) {
		return row, err
	}
	return nil, nil
}

// partKeys reads the rows of its reader but for the planted bugs keyFirstFinds and keyRangePast.
type partKeys struct {
	reader
	bugs keyBugs
}

func (p partKeys) get(ctx context.Context, name string, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	if p.bugs.keyFirstFinds && len(key) > 1 {
		return firstOfPart(ctx, p.reader, name, key)
	}
	return p.reader.get(ctx, name, key, columns)
}

func (p partKeys) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	if n := len(s.Equal); p.bugs.keyRangePast && s.Index == "" && n > 0 {
		if s.Lower.Value == nil && s.Upper.Value == nil {
			s.Equal, s.Lower = s.Equal[:n-1], core.Bound{Value: s.Equal[n-1]}
		} else {
			s.Upper = core.Bound{}
		}
	}
	return p.reader.scan(ctx, name, s)
}

// setBugs are the planted bugs of IN and NOT IN of a subquery.
type setBugs struct {
	// inNullForgotten makes NOT IN beside a NULL among the values true of a value that is not one of them.
	inNullForgotten bool
	// inNullFound makes a NULL on the left equal to a NULL among the values.
	inNullFound bool
	// inEmptyNull makes NULL NOT IN no value NULL, and not true.
	inEmptyNull bool
	// inOwnChanges makes an update or a delete change the rows that it finds one at a time, and read its
	// subqueries again after each change.
	inOwnChanges bool
	// inUncharged keeps the values outside the budget of the statement.
	inUncharged bool
	// inDuplicates gives a row once for each time that the subquery gives its value, as a join does.
	inDuplicates bool
	// inValueOrder gives the rows of one table in the order in which the subquery gives their values, as a
	// lookup of each value does.
	inValueOrder bool
	// inFirstColumn takes the first column of a subquery of several.
	inFirstColumn bool
	// inKept keeps the values from the last run of a statement whose plan prints alike.
	inKept bool
	// inLimitDropped drops the ORDER BY and the LIMIT of the subquery.
	inLimitDropped bool
	// inErrorLost ends the values at a row that fails, and drops its error.
	inErrorLost bool
	// inHavingEarly tests a condition of HAVING with IN of a subquery on each row, and not on each group.
	inHavingEarly bool
}

// resolvedBugs are the planted bugs of what the runs of a text share: see [resolution]. An engine with them alone keeps texts.
type resolvedBugs struct {
	// resolvedDrop ignores a missing table, resolvedPartIndex an index
	// added to a table read only by a subquery.
	resolvedDrop, resolvedPartIndex bool
	// resolvedTypes reuses a choice for other types. resolvedCheck
	// assumes a column comparison passed merely because names did.
	resolvedTypes, resolvedCheck bool
	// resolvedItems lets two runs bind the same select list.
	resolvedItems bool
	// resolvedIndexKept takes a resolution though the indexes of a table are others than those that it was made from.
	resolvedIndexKept bool
	// resolvedTableKept takes one though a table has got more columns after those that it had.
	resolvedTableKept bool
	// resolvedLent lets each row of a select that is kept whole overwrite the one before it, also for a caller that keeps them.
	resolvedLent bool
	// resolvedRolledBack takes one made since the engine changed the schema last, also where a rollback has taken that change
	// back, or where the transaction with it is another one that is open. A table has lost no column since.
	resolvedRolledBack bool
	// resolvedRefusal gives a select that was refused the same refusal ever after.
	resolvedRefusal bool
	// resolvedValues gives every run of a [directPlan] the values of the first, resolvedLimit the count of its LIMIT, and
	// resolvedLengths takes values of any length after the first.
	resolvedValues, resolvedLimit, resolvedLengths bool
}

// keptChanges is the key of the number of changes of the schema in [Engine.kept], keptResolution that of the number of them
// before a resolution was made, keptRefusal that of the refusal of a text, and keptValues and keptLimit those of
// the conditions and of the count of the LIMIT of the first run of a [directPlan].
type (
	keptChanges    struct{}
	keptResolution struct{ *resolution }
	keptRefusal    struct{ *planned }
	keptValues     struct{ *directPlan }
	keptLimit      struct{ *directPlan }
)

// changed counts the plan p, which succeeded, if it changes the schema.
func (e *Engine) changed(p Plan) {
	if e.bugs.resolvedRolledBack && !setsChanges(p) {
		n, _ := e.kept.LoadOrStore(keptChanges{}, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
	}
}

// changes counted by [Engine.changed].
func (e *Engine) changes() int64 {
	n, ok := e.kept.Load(keptChanges{})
	if !ok {
		return 0
	}
	return n.(*atomic.Int64).Load()
}

// taken reports whether the resolution holds in the transaction of r, or a planted bug takes it all the same.
func (e *Engine) taken(ctx context.Context, res *resolution, r reader) bool {
	if e.bugs.resolvedBugs == (resolvedBugs{}) {
		return res.holds(ctx, r)
	}
	if e.bugs.resolvedRolledBack {
		at, ok := e.kept.Load(keptResolution{res})
		return ok && at == e.changes() && !slices.ContainsFunc(res.tables, func(t resolvedTable) bool {
			// The engine would read a column that the rows do not have.
			table, err := r.table(ctx, t.name)
			return err == nil && table != nil && len(table.GetColumns()) < len(t.table.GetColumns())
		}) || res.holds(ctx, r)
	}
	as := *res
	as.tables = slices.Clone(res.tables)
	for i := range as.tables {
		t := &as.tables[i]
		if e.bugs.resolvedDrop {
			if table, err := r.table(ctx, t.name); err == nil && table == nil {
				t.table, t.indexed = nil, false
			}
		}
		if e.bugs.resolvedPartIndex && res.subs != nil && i > 0 {
			if indexes, err := r.indexes(ctx, t.name); err == nil && len(indexes) > len(t.indexes) {
				t.indexed = false
			}
		}
		if e.bugs.resolvedTableKept {
			table, err := r.table(ctx, t.name)
			was := t.table.GetColumns()
			if err == nil && table != nil && len(table.GetColumns()) > len(was) && slices.EqualFunc(was, table.GetColumns()[:len(was)], func(a, b *s4qlpb.Column) bool { return proto.Equal(a, b) }) {
				t.table = table
			}
		}
		if e.bugs.resolvedIndexKept {
			t.indexed = false
		}
	}
	return as.holds(ctx, r)
}

// refused gives the refusal err of the select p, or the one that it had before with the planted bug resolvedRefusal.
func (e *Engine) refused(p *planned, err error) error {
	if e == nil || !e.bugs.resolvedRefusal || p == nil {
		return err
	}
	if _, refused := err.(*stmt.NotSupportedError); refused {
		e.kept.Store(keptRefusal{p}, err)
	}
	if was, ok := e.kept.Load(keptRefusal{p}); ok {
		return was.(error)
	}
	return err
}

// schemaBugs are the planted bugs of sqlite_master, each of which changes what a query reads of it.
type schemaBugs struct {
	// schemaDroppedKept lists a table that an earlier listing of the engine had, after it is dropped.
	schemaDroppedKept bool
	// schemaOwnerNext lists each index of a table under the next table in the order of the names.
	schemaOwnerNext bool
	// schemaOwnerFolded lists each index under the name of its table in lower case.
	schemaOwnerFolded bool
	// schemaAutomaticMissing leaves out the indexes of the constraints of uniqueness.
	schemaAutomaticMissing bool
	// schemaAutomaticNumbered numbers the indexes of the constraints of a table one after another, also
	// over the number that SQLite gives the index of the primary key.
	schemaAutomaticNumbered bool
	// schemaKeyListed lists an index of each primary key, as SQLite does for a table with rowids.
	schemaKeyListed bool
	// schemaOutside lists, in a write transaction, the objects that there are outside it.
	schemaOutside bool
	// schemaRolledBack keeps the listing of a write transaction that rolled back, for the queries outside a
	// write transaction, until the engine commits another one or changes the schema.
	schemaRolledBack bool
	// schemaStale keeps the first listing of the engine until it changes the schema itself, whatever another
	// instance does.
	schemaStale bool
	// schemaBoundOpen reads a closed bound of a scan, of <= or >=, as an open one, of < or >.
	schemaBoundOpen bool
	// schemaOrderFirst sorts by the first column of an order alone.
	schemaOrderFirst bool
}

// keptObjects is the key of a listing in [Engine.kept] for a planted bug of the name.
type keptObjects string

// keptListing is the listing that [schemaBugs.schemaRolledBack] and [schemaBugs.schemaStale] keep.
const keptListing = keptObjects("last")

// schemaReader gives r, or with a planted bug of [schemaBugs] r with another sqlite_master, for a query of
// the engine e, in a write transaction if writing.
func (b bugs) schemaReader(e *Engine, r reader, writing bool) reader {
	if b.schemaBugs == (schemaBugs{}) {
		return r
	}
	return otherSchema{reader: r, bugs: b.schemaBugs, e: e, writing: writing}
}

// otherSchema reads sqlite_master as its bugs say, and every other table as its reader does.
type otherSchema struct {
	reader
	bugs    schemaBugs
	e       *Engine
	writing bool
}

// Aborted is that of the transaction.
func (o otherSchema) Aborted() error {
	switch r := o.reader.(type) {
	case coreReadTx:
		return r.r.Aborted()
	case coreTx:
		return r.tx.Aborted()
	}
	return nil
}

// Objects of the schema as the bugs list them.
func (o otherSchema) Objects(ctx context.Context) ([]core.Object, error) {
	r := o.reader
	if o.bugs.schemaOutside && o.writing {
		r = committedReader{reader: r, db: o.e.db}
	}
	if kept, ok := o.e.kept.Load(keptListing); ok && !o.writing {
		return kept.([]core.Object), nil
	}
	objects, err := listing(ctx, r)
	if err != nil {
		return nil, err
	}
	if o.bugs.schemaStale && !o.writing {
		o.e.kept.Store(keptListing, objects)
	}
	return o.changed(objects), nil
}

// listing gives the objects of the rows of sqlite_master that r reads.
func listing(ctx context.Context, r reader) ([]core.Object, error) {
	var objects []core.Object
	for row, err := range cursorRows(r.scan(ctx, schemaName, core.IndexScan{})) {
		if err != nil {
			return nil, err
		}
		objects = append(objects, core.Object{Index: row[0].GetText() == "index", Name: row[1].GetText(), Table: row[2].GetText()})
	}
	return objects, nil
}

// changed objects, as the bugs that change single ones of them list them.
func (o otherSchema) changed(objects []core.Object) []core.Object {
	var tables []string
	automatic := map[string][]string{}
	for _, x := range objects {
		if !x.Index {
			tables = append(tables, x.Name)
		} else if strings.HasPrefix(x.Name, "sqlite_autoindex_") {
			automatic[x.Table] = append(automatic[x.Table], x.Name)
		}
	}
	slices.Sort(tables)
	changed := slices.Clone(objects)
	if o.bugs.schemaDroppedKept {
		for _, table := range tables {
			o.e.kept.Store(keptObjects("table "+table), table)
		}
		o.e.kept.Range(func(key, table any) bool {
			if _, ok := key.(keptObjects); ok && !slices.Contains(tables, table.(string)) {
				changed = append(changed, core.Object{Name: table.(string), Table: table.(string)})
			}
			return true
		})
	}
	if o.bugs.schemaAutomaticMissing {
		changed = slices.DeleteFunc(changed, func(x core.Object) bool { return slices.Contains(automatic[x.Table], x.Name) })
	}
	for i, x := range changed {
		at := slices.Index(automatic[x.Table], x.Name)
		switch {
		case !x.Index:
		case o.bugs.schemaOwnerNext:
			changed[i].Table = tables[(slices.Index(tables, x.Table)+1)%len(tables)]
		case o.bugs.schemaOwnerFolded:
			changed[i].Table = fold(x.Table)
		case o.bugs.schemaAutomaticNumbered && at >= 0:
			changed[i].Name = fmt.Sprint("sqlite_autoindex_", x.Table, "_", at+1)
		}
	}
	if o.bugs.schemaKeyListed {
		for _, table := range tables {
			n := 1
			for slices.Contains(automatic[table], fmt.Sprint("sqlite_autoindex_", table, "_", n)) {
				n++
			}
			changed = append(changed, core.Object{Index: true, Name: fmt.Sprint("sqlite_autoindex_", table, "_", n), Table: table})
		}
	}
	return changed
}

func (o otherSchema) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	if !isSchema(name) {
		return o.reader.scan(ctx, name, s)
	}
	if o.bugs.schemaBoundOpen {
		s.Lower.Open, s.Upper.Open = true, true
	}
	if o.bugs.schemaOrderFirst && len(s.Order) > 1 {
		s.Order = s.Order[:1]
	}
	return scanSchema(ctx, o, s)
}

func (o otherSchema) get(ctx context.Context, name string, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	if !isSchema(name) {
		return o.reader.get(ctx, name, key, columns)
	}
	return getSchema(ctx, o, key, columns)
}

// lateralBugs are the planted bugs of correlated subqueries.
type lateralBugs struct {
	// lateralOnce runs the subquery with the values of the first row for every row.
	lateralOnce bool
	// lateralPrevious runs the subquery with the values of the row before.
	lateralPrevious bool
	// lateralNullMatches makes a column of the subquery that is NULL equal to a NULL of the statement.
	lateralNullMatches bool
	// lateralNullExists makes NOT EXISTS not true where a column of the statement that the subquery names is
	// NULL, as NOT IN is.
	lateralNullExists bool
	// lateralTurned turns the direction of the first term of the ORDER BY of a scalar subquery.
	lateralTurned bool
	// lateralOutward takes a name of a condition of the subquery that both have for a column of the statement.
	lateralOutward bool
	// lateralCommitted reads the rows of the subquery as they are outside the transaction of the statement.
	lateralCommitted bool
	// lateralUncharged keeps the spools of the runs outside the budget of the statement.
	lateralUncharged bool
	// lateralKeepsCharge gives nothing back to the budget after a run.
	lateralKeepsCharge bool
	// lateralRowKept gives the value of the run before for a run without a row, which gives NULL.
	lateralRowKept bool
	// lateralFirstTaken gives the first of several rows, as SQLite does, and not the error of s4ql.
	lateralFirstTaken bool
	// lateralEager runs the subquery before the conditions that stand before it.
	lateralEager bool
}

// repeats reports whether the values are those of the last lookup, for the planted bug joinLookupKept.
func (h *heldLookups) repeats(values []*s4qlpb.Value) bool {
	same := h.last != nil && slices.EqualFunc(h.last, values, func(a, b *s4qlpb.Value) bool { return proto.Equal(a, b) })
	h.last = cloneValues(values)
	return same
}

// keepsOuter reports whether a planted bug keeps the values of an outer row for a later one.
func (j *nestedLoop) keepsOuter() bool { return j.bugs.chainEarlierRow || j.bugs.joinKeyKept }

// lateralRow gives the row whose values the subquery runs with for one of the planted bugs, or row, and keeps
// it for the next run.
func (l *lateral) lateralRow(row []*s4qlpb.Value) []*s4qlpb.Value {
	b, kept := l.checked.how.bugs, l.kept
	if !b.lateralOnce && !b.lateralPrevious {
		return row
	}
	if kept == nil || b.lateralPrevious {
		l.kept = cloneValues(row)
	}
	if kept == nil {
		return row
	}
	return kept
}

// nullArgument reports whether a column of the statement that the subquery names is NULL in the row.
func (l *lateral) nullArgument(row []*s4qlpb.Value) bool {
	return l.uses(func(position int) bool { return position >= 0 && row[position].HasNull() })
}

// nullMatched is the query with IS NULL in place of = beside each of the arguments args that is NULL, for the
// planted bug lateralNullMatches.
func nullMatched(q *Query, args []*s4qlpb.Value) *Query {
	selected := new(*q.Select)
	selected.Where = slices.Clone(selected.Where)
	for i, c := range selected.Where {
		if c.Operator == stmt.OpEqual && c.Value.Parameter > 0 && args[c.Value.Parameter-1].HasNull() {
			selected.Where[i].Operator, selected.Where[i].Value = stmt.OpIsNull, stmt.Term{}
		}
	}
	changed := queryOf(selected)
	changed.Set, changed.Select = q.Set, selected
	return changed
}

// outward reports whether the name n, which the table of the subquery has, is one of the statement for the
// planted bug lateralOutward: one without a table that only the WHERE of the subquery has, and that is not of the
// key, which [subqueries.correlate] can select.
func (b bugs) outward(in *inner, n stmt.Name, outer map[string]int) bool {
	if _, found := outer[n.Fold()]; !b.lateralOutward || !found || n.Qualifier != "" {
		return false
	}
	only := !slices.ContainsFunc(primaryKey(in.s.table), func(i int) bool { return fold(displayName(in.s.table.GetColumns()[i].GetName())) == n.Fold() })
	namesOf(in.query, func(o stmt.Name, at clause) {
		only = only && (o.Fold() != n.Fold() || at == inConditions || at == inOn)
	})
	return only
}

// eagerly gives the conditions with those that have a correlated subquery first, for the planted bug lateralEager.
func (b bugs) eagerly(conditions []condition) []condition {
	if !b.lateralEager {
		return conditions
	}
	var first, rest []condition
	for _, c := range conditions {
		if c.correlated() {
			first = append(first, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(first, rest...)
}

// committedReader gives the schema of a write transaction, and the rows as they are outside it, for the planted
// bug lateralCommitted.
type committedReader struct {
	reader
	db database
}

// outside calls f with a read transaction beside the write transaction.
func (r committedReader) outside(ctx context.Context, name string, f func(readTx) error) error {
	c, err := r.db.reader(ctx)
	if err != nil {
		return err
	}
	tx, err := c.read(ctx)
	if err == nil {
		var t *s4qlpb.CreateTable
		if t, err = tx.table(ctx, name); err == nil && t != nil {
			err = f(tx)
		}
		err = errors.Join(err, tx.end(ctx))
	}
	return errors.Join(err, c.close(ctx))
}

func (r committedReader) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	return &heldCursor{load: func() (rows [][]*s4qlpb.Value, err error) {
		err = r.outside(ctx, name, func(tx readTx) error {
			if s.Index != "" {
				// An index that the transaction made serves no row outside it.
				if ix, err := tx.index(ctx, s.Index); err != nil || ix == nil {
					return err
				}
			}
			for row, err := range cursorRows(tx.scan(ctx, name, s)) {
				if err != nil {
					return err
				}
				rows = append(rows, slices.Clone(row))
			}
			return nil
		})
		return rows, err
	}}
}

func (r committedReader) get(ctx context.Context, name string, key []*s4qlpb.Value, columns []int) (row []*s4qlpb.Value, err error) {
	err = r.outside(ctx, name, func(tx readTx) error {
		row, err = tx.get(ctx, name, key, columns)
		return err
	})
	return row, err
}

// valueBugs are the planted bugs of the expressions of VALUES, which change nothing for an insert of
// literals and arguments alone.
type valueBugs struct {
	// valuesTimePerRow makes the expressions of each row read a time of their own.
	valuesTimePerRow bool
	// valuesTimeApart makes the expressions of VALUES read another time than the rest of the statement,
	// the defaults of the same rows among it.
	valuesTimeApart bool
	// valuesRandomOnce gives an expression that calls randomblob in a row after the first the value
	// that the first row has in its place, if that calls it too.
	valuesRandomOnce bool
	// valuesAllFirst computes the expressions of every row before the statement writes the first, so
	// that an error of a later row comes before that of a constraint of an earlier one.
	valuesAllFirst bool
	// valuesUnchecked stores the value of an expression without the check of its type.
	valuesUnchecked bool
	// valuesExcludedNull makes excluded.c of a column that an expression gives NULL.
	valuesExcludedNull bool
	// valuesArgumentsOfFirst gives an expression in a row after the first the arguments that the first
	// row has in the same places.
	valuesArgumentsOfFirst bool
	// valuesErrorNull gives NULL for an expression whose evaluation fails.
	valuesErrorNull bool
	// valuesKeptOnError ends the statement at a row whose expression fails, with success and with the
	// rows before it.
	valuesKeptOnError bool
	// valuesDefaultForNull gives a column whose expression is NULL its default.
	valuesDefaultForNull bool
}

// plantEnv changes env, that of the expressions of VALUES, for the planted bugs valuesTimePerRow and
// valuesTimeApart, of which the first calls it for each row.
func (b valueBugs) plantEnv(env expr.Env, e *Engine, row bool) expr.Env {
	if b.valuesTimePerRow && row || b.valuesTimeApart && !row {
		m := moment{host: e.host}
		env.Now = m.now
	}
	return env
}

// ofFirst gives the value of the expression at index k of the n-th row for the planted bug
// valuesRandomOnce: that of the first row in the same place, or nil.
func (i *insert) ofFirst(n, k int) *s4qlpb.Value {
	if n == 0 || !i.wrong.valuesRandomOnce || !i.values[n][k].e.Random() || i.first == nil {
		return nil
	}
	position := i.values[n][k].position
	for _, v := range i.values[0] {
		if v.position == position && v.e.Random() {
			return i.first[position]
		}
	}
	return nil
}

// argumentsOfFirst gives the expression e of the n-th row with the parameters that the first row has,
// for the planted bug valuesArgumentsOfFirst: each one as many places before its own as a row of the
// text has parameters.
func (i *insert) argumentsOfFirst(n int, e stmt.Expression) stmt.Expression {
	if n == 0 || !i.wrong.valuesArgumentsOfFirst {
		return e
	}
	perRow := 0
	var count func(e stmt.Expression)
	count = func(e stmt.Expression) {
		if e.Kind == stmt.ExprParameter {
			perRow++
		}
		for _, o := range e.Operands {
			count(o)
		}
	}
	for _, x := range i.exprs[0] {
		switch x := x.(type) {
		case *Parameter:
			perRow++
		case *Arithmetic:
			count(x.Expression)
		}
	}
	var of func(e stmt.Expression) stmt.Expression
	of = func(e stmt.Expression) stmt.Expression {
		if e.Kind == stmt.ExprParameter && perRow > 0 {
			e.Parameter = (e.Parameter-1)%perRow + 1
		}
		e.Operands = slices.Clone(e.Operands)
		for k, o := range e.Operands {
			e.Operands[k] = of(o)
		}
		return e
	}
	return of(e)
}

// nameBugs are the planted bugs of what a name and a position stand for, and of the order in which they are looked up.
type nameBugs struct {
	// nameOnFirst looks up the names of the ON of a join before those of WHERE, as their order in the text suggests.
	nameOnFirst bool
	// nameGroupAlias takes a name of GROUP BY that is an alias and a column of the table for the alias.
	nameGroupAlias bool
	// nameOrderColumn takes a name of ORDER BY that is an alias and a column of the table for the column.
	nameOrderColumn bool
	// nameFromZero counts the positions of ORDER BY from zero.
	nameFromZero bool
	// nameValuePosition takes an alias in ORDER BY of an integer literal for the position that the literal is.
	nameValuePosition bool
	// nameTableColumns takes a position of ORDER BY for that of a column of the table.
	nameTableColumns bool
	// nameStarOne counts a * as one column in the positions of ORDER BY.
	nameStarOne bool
	// nameStarLast takes a name of ORDER BY for an alias after a * before it takes the column of the * of that name.
	nameStarLast bool
	// namePendingLost goes on past an AND or an OR in parentheses after a name that is missing.
	namePendingLost bool
	// nameAmbiguous takes a name of WHERE and of ON that both tables of a join have for the column of the first.
	nameAmbiguous bool
	// nameGroupRange gives the error of a position in GROUP BY before those of ORDER BY.
	nameGroupRange bool
	// nameOneSpelling takes a column in an expression beside GROUP BY for a term of it only where it is written
	// as there, with its table or without.
	nameOneSpelling bool
}

// returningBugs are the planted bugs of a RETURNING that computes values, which change nothing for one of
// * and columns alone.
type returningBugs struct {
	// returningOld makes an update compute each value of its RETURNING over the row as it was before the
	// update.
	returningOld bool
	// returningGone makes a delete compute each value of its RETURNING over the row that is there after it,
	// whose every column is NULL.
	returningGone bool
	// returningNothing makes RETURNING give the row that DO NOTHING passes over.
	returningNothing bool
	// returningClock makes the expressions of RETURNING read the clock again.
	returningClock bool
	// returningDrawsOnce computes a value with random bytes for the first row, and gives it to each other.
	returningDrawsOnce bool
	// returningErrorKept leaves out a row whose RETURNING fails, and the statement succeeds.
	returningErrorKept bool
	// returningErrorLate gives the error of a RETURNING once every row is written, so that the error of a
	// later row comes first.
	returningErrorLate bool
	// returningDivisionNull gives NULL for a value of RETURNING that divides by zero.
	returningDivisionNull bool
	// returningConstantLate computes nothing of a RETURNING before the first row.
	returningConstantLate bool
	// returningPartEarly computes the parts of a constant with a call in RETURNING before the first row.
	returningPartEarly bool
	// returningLikeEarly computes a LIKE without a column in RETURNING before the first row, as an operator.
	returningLikeEarly bool
	// returningExecBlind computes nothing of a RETURNING through [Conn.Exec].
	returningExecBlind bool
	// returningAliasLost names the columns of RETURNING without their aliases.
	returningAliasLost bool
	// returningStarLast gives the columns of a * in RETURNING after every other result column.
	returningStarLast bool
	// returningWholeReal gives the value of a REAL column that a CASE or a function in RETURNING chose, of an
	// insert or an update too, where SQLite gives a whole number as an integer.
	returningWholeReal bool
}

// calls reports whether SQLite computes e, which has no column, whole with the first row: whether it has a
// call. The planted bug returningLikeEarly takes LIKE for none.
func (b returningBugs) calls(e stmt.Expression) bool {
	if b.returningLikeEarly && e.Kind == stmt.ExprLike {
		return slices.ContainsFunc(e.Operands, stmt.Expression.Calls)
	}
	return e.Calls()
}

// plantResults gives the result columns of a RETURNING for the planted bugs returningAliasLost and
// returningStarLast.
func (b returningBugs) plantResults(results []ResultColumn) []ResultColumn {
	results = slices.Clone(results)
	for i := range results {
		if b.returningAliasLost {
			results[i].Alias = stmt.Name{}
		}
	}
	if b.returningStarLast {
		slices.SortStableFunc(results, func(x, y ResultColumn) int {
			return cmp.Compare(map[bool]int{true: 1}[x.Star], map[bool]int{true: 1}[y.Star])
		})
	}
	return results
}

// plantItem computes the item of a RETURNING over the row for the planted bugs of single values. A bug
// that ends the statement's evaluation of the row gives errLeftOut.
func (r *returning) plantItem(i int, it resultItem, row []*s4qlpb.Value) (*s4qlpb.Value, error) {
	if it.bound == nil {
		return r.list.valueOf(it, row)
	}
	b := r.planted
	switch {
	case b.returningOld && r.was != nil:
		row = r.was
	case b.returningGone && r.gone:
		row = make([]*s4qlpb.Value, len(row))
		for i := range row {
			row[i] = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
		}
	}
	if v := r.drawn[i]; v != nil {
		return v, nil
	}
	v, err := r.list.valueOf(it, row)
	switch {
	case err != nil && b.returningDivisionNull && errors.Is(err, expr.ErrDivisionByZero):
		return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build(), nil
	case err != nil && b.returningErrorKept:
		return nil, errLeftOut
	case err != nil && b.returningErrorLate:
		if r.late == nil {
			r.late = err
		}
		return nil, errLeftOut
	case err == nil && b.returningDrawsOnce && it.arithmetic.Expression.Random():
		if r.drawn == nil {
			r.drawn = map[int]*s4qlpb.Value{}
		}
		r.drawn[i] = v
	}
	return v, err
}

// errLeftOut leaves a row out of a RETURNING, for the planted bugs of [returning.plantItem].
var errLeftOut = errors.New("left out by a planted bug")

// fault that is planted in the evaluation of a CASE, a function, or a CAST, or 0.
func (b bugs) fault() expr.Fault {
	switch {
	case b.choiceEager:
		return expr.FaultEager
	case b.coalesceLast:
		return expr.FaultLastNotNull
	case b.ifnullTurned:
		return expr.FaultIfnullTurned
	case b.nullifSecond:
		return expr.FaultNullifSecond
	case b.caseLastTrue:
		return expr.FaultLastTrue
	case b.caseNullTrue:
		return expr.FaultNullTrue
	case b.caseElseZero:
		return expr.FaultElseZero
	case b.caseNullsEqual:
		return expr.FaultNullsEqual
	case b.caseFirstType:
		return expr.FaultFirstType
	case b.lengthBytes:
		return expr.FaultLengthBytes
	case b.substrZero:
		return expr.FaultSubstrZero
	case b.substrStart:
		return expr.FaultSubstrStart
	case b.upperUnicode:
		return expr.FaultUpperUnicode
	case b.lowerUnicode:
		return expr.FaultLowerUnicode
	case b.hexLower:
		return expr.FaultHexLower
	case b.hexNull:
		return expr.FaultHexNull
	case b.concatTurned:
		return expr.FaultConcatTurned
	case b.concatNull:
		return expr.FaultConcatNull
	case b.trimSpaces:
		return expr.FaultTrimSpaces
	case b.replaceEmpty:
		return expr.FaultReplaceEmpty
	case b.castRounds:
		return expr.FaultCastRounds
	case b.castHex:
		return expr.FaultCastHex
	case b.instrBytes:
		return expr.FaultInstrBytes
	case b.nullArgument:
		return expr.FaultNullArgument
	case b.extremeNull:
		return expr.FaultExtremeNull
	case b.roundEven:
		return expr.FaultRoundEven
	case b.jsonComma:
		return expr.FaultJSONComma
	case b.jsonFirstName:
		return expr.FaultJSONFirstName
	case b.jsonMalformedNull:
		return expr.FaultJSONMalformed
	case b.jsonLastOff:
		return expr.FaultJSONLast
	case b.jsonSplitName:
		return expr.FaultJSONSplitName
	case b.jsonMissingNull:
		return expr.FaultJSONMissing
	case b.jsonSpace:
		return expr.FaultJSONSpace
	case b.jsonCanonical:
		return expr.FaultJSONCanonical
	case b.jsonEscaped:
		return expr.FaultJSONEscaped
	case b.jsonNullText:
		return expr.FaultJSONNull
	case b.jsonTrueAny:
		return expr.FaultJSONTrue
	case b.jsonWide:
		return expr.FaultJSONWide
	}
	return 0
}

// columnBugs are the planted bugs of ALTER TABLE ADD COLUMN and DROP COLUMN.
type columnBugs struct {
	// addedEarly makes a query read a table of four columns or more with its last two columns in the
	// other order, as one does that puts a column that was added in another position.
	addedEarly bool
	// addedUnseen makes an insert bind its values against the columns that its table had at the first
	// insert of the engine, also after a column was added.
	addedUnseen bool
	// addedNullable makes the column take NULL also where it says NOT NULL.
	addedNullable bool
	// addedDefaultLost adds the column without its default.
	addedDefaultLost bool
	// dropByPlace makes a drop of a column take its place among the columns outside the primary key for its
	// position in the table.
	dropByPlace bool
	// dropFirstHeld makes a drop of a column see an index only by the first of its columns.
	dropFirstHeld bool
}

// renameBugs are the planted bugs of ALTER TABLE RENAME, each of what an instance takes for the schema after a
// rename of its own. The names that it renamed are in renamed, which is nil without one of the bugs.
type renameBugs struct {
	// renamedReadable finds a table by a name that it had before a rename too, where no other table has it.
	renamedReadable bool
	// renamedIndexLost does not see an index of a column or of a table with a name that a rename has given.
	renamedIndexLost bool
	// renamedUniqueLost does not see a unique set of a column or of a table with a name that a rename has given.
	renamedUniqueLost bool
	// renamedDefaultLost does not see the default of a column with a name that a rename has given, or of one of a
	// table with such a name.
	renamedDefaultLost bool
	renamed            *renamedNames
}

// windowUncharged gives usage only the numbers of the spools apart, whose budgets are their own: the
// planted bug windowUncharged.
type windowUncharged struct {
	source
	apart []*core.SpoolUsage
	usage *core.SpoolUsage
}

func (w *windowUncharged) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		name := func() {
			w.usage.Used, w.usage.Rows, w.usage.Bytes = false, 0, 0
			for _, u := range w.apart {
				w.usage.Used, w.usage.Rows, w.usage.Bytes = w.usage.Used || u.Used, w.usage.Rows+u.Rows, w.usage.Bytes+u.Bytes
			}
		}
		w.source.rows(ctx)(func(row []*s4qlpb.Value, err error) bool {
			name()
			return yield(row, err)
		})
		name()
	}
}

// countedAgain counts the rows of [windowInput.unfiltered] after those of the input, for the planted bug windowCountUnfiltered.
type countedAgain struct {
	rowWork
	ctx context.Context
	w   *windowInput
}

func (c *countedAgain) end(err error) ([]*s4qlpb.Value, verdict, error) {
	if err != nil {
		return nil, goOn, err
	}
	c.w.counts.rows = 0
	for _, err := range c.w.unfiltered.rows(c.ctx) {
		if err != nil {
			return nil, goOn, err
		}
		c.w.counts.rows++
	}
	return nil, goOn, nil
}

// cursorBugs are the planted bugs of the cursors of the queries, which the push form of the same rows does not
// have.
type cursorBugs struct {
	// cursorDropsLast leaves out the last of several rows.
	cursorDropsLast bool
	// cursorLimitMore gives a row more than a LIMIT of at least one row.
	cursorLimitMore bool
	// cursorErrorEarly gives the error of a condition in place of the row before it.
	cursorErrorEarly bool
	// cursorSortStops makes the first call of a cursor over a sort take no more than two rows of its source.
	cursorSortStops bool
	// cursorKeepsRead leaves the read transaction open where the rows of a cursor end before the last one.
	cursorKeepsRead bool
	// cursorKeepsSpool does not close the spool of a cursor.
	cursorKeepsSpool bool
	// cursorGroupEarly gives a group before its last row, if it has several, which is then in no group.
	cursorGroupEarly bool
	// cursorGroupSkips loses the row at which a group is given, the first of the next one.
	cursorGroupSkips bool
	// cursorDistinctForgets forgets the last distinct row when it is given, and gives it again for an equal one.
	cursorDistinctForgets bool
	// cursorKeepsGroup is where a cursor leaves the key of its last group at its close, with which the next one over keys of
	// the same types begins, or nil.
	cursorKeepsGroup *keptGroup
	// cursorJoinHolds goes on with the inner rows of an outer row of a join for the next one, once it has given a pair of them.
	cursorJoinHolds bool
	// cursorOuterLost loses the outer row after one that a join has given pairs of.
	cursorOuterLost bool
	// cursorInnerLate closes the inner scan of a join after its source.
	cursorInnerLate bool
	// cursorKeepsMatch is where a cursor leaves at its close whether the last outer row of a left join had a match, which the first one
	// of the next left join then has too, or nil.
	cursorKeepsMatch *keptMatch
	// cursorBodyErrorLost ends the rows of a body at its error, without the error.
	cursorBodyErrorLost bool
	// cursorArmTwice reads the first arm of a compound twice.
	cursorArmTwice bool
	// cursorWindowRest gives a row the number of the rows that are left for that of all rows, as count(*) over ().
	cursorWindowRest bool
	// cursorKeepsCount is where a cursor leaves at its close the number of the rows of its window, from which the next one counts, or
	// nil.
	cursorKeepsCount *atomic.Int64
}

// in gives the cursor c of a query with the planted bugs.
func (b cursorBugs) in(c cursor) cursor {
	if b == (cursorBugs{}) {
		return c
	}
	if c = b.below(c); b.cursorDropsLast {
		return &aheadCursor{cursor: c, dropsLast: true}
	}
	return c
}

func (b cursorBugs) below(c cursor) cursor {
	switch c := c.(type) {
	case *spoolCursor:
		c.stops, c.keeps = b.cursorSortStops, b.cursorKeepsSpool
	case *armsCursor:
		c.planted = b
	case *passCursor:
		if c.src == nil {
			// Only a [lazy] makes its source later.
			if c.planted = b; b.cursorBodyErrorLost {
				return &errorLost{cursor: c}
			}
			return c
		}
		c.src = b.below(c.src)
		switch p := c.p.(type) {
		case *nestedLoop:
			c.p = &cursorJoins{nestedLoop: p, b: b}
		case *windowTotals:
			c.p = &cursorTotals{windowTotals: p, b: b}
		}
		if l, ok := c.p.(*limit); ok && b.cursorLimitMore && l.n > 0 {
			c.p = &limit{src: l.src, n: l.n + 1}
		}
		if _, ok := c.p.(*filter); ok && b.cursorErrorEarly {
			return &aheadCursor{cursor: c, errorEarly: true}
		}
		if a, ok := c.p.(*aggregate); ok {
			if b.cursorGroupEarly && !a.firstRow {
				c.src = &groupEnds{cursor: c.src, a: a}
			}
			c.p = &cursorGroups{aggregate: a, b: b}
		}
	case *inputCursor:
		b.below(c.spoolCursor)
	}
	return c
}

// cursorJoins are the rows of a join with the planted bugs of the work of its cursor.
type cursorJoins struct {
	*nestedLoop
	b cursorBugs
}

func (j *cursorJoins) pass(ctx context.Context) (passing, error) {
	work, err := j.nestedLoop.pass(ctx)
	if work == nil {
		return nil, err
	}
	return &joiningBug{joining: work.(*joining), b: j.b}, err
}

// joiningBug has the planted bugs of the cursor of a join.
type joiningBug struct {
	*joining
	b cursorBugs
	// gave is whether the work on the last outer row has given a pair, lost whether the next one is lost, and later whether
	// the first one has ended.
	gave, lost, later bool
	panicked          bool
}

func (g *joiningBug) row(outer []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	if g.lost {
		g.lost = false
		return nil, goOn, nil
	}
	out, then, err := g.joining.row(outer)
	g.gave = g.gave || then == again
	if then == again && g.b.cursorJoinHolds {
		then = goOn
	}
	if then == goOn {
		if kept := g.b.cursorKeepsMatch; kept != nil && !g.later && g.j.leftJoin && !g.matched && kept.matched.Load() {
			out = nil
		}
		g.lost, g.gave, g.later = g.b.cursorOuterLost && g.gave, false, true
	}
	return out, then, err
}

func (g *joiningBug) leave(panicked bool) {
	if g.b.cursorInnerLate {
		g.panicked = panicked
		return
	}
	g.joining.leave(panicked)
}

func (g *joiningBug) close() {
	g.joining.leave(g.panicked)
	if kept := g.b.cursorKeepsMatch; kept != nil && g.j.leftJoin {
		kept.matched.Store(g.matched)
	}
	g.joining.close()
}

// keptMatch is whether the last outer row of the last left join had a match, for the planted bug cursorKeepsMatch.
type keptMatch struct{ matched atomic.Bool }

// errorLost has the planted bug cursorBodyErrorLost.
type errorLost struct{ cursor }

func (c *errorLost) next() ([]*s4qlpb.Value, error) {
	row, err := c.cursor.next()
	if err != nil {
		return nil, nil
	}
	return row, nil
}

// cursorTotals are the rows with the values of the window functions, with the planted bugs of the work of their cursor.
type cursorTotals struct {
	*windowTotals
	b cursorBugs
}

func (t *cursorTotals) pass(ctx context.Context) (passing, error) {
	work, err := t.windowTotals.pass(ctx)
	if err != nil {
		return nil, err
	}
	kept := int64(0)
	if t.b.cursorKeepsCount != nil {
		kept = t.b.cursorKeepsCount.Load()
	}
	return &totalsBug{passing: work, t: t, kept: kept}, nil
}

// totalsBug has the planted bugs cursorWindowRest and cursorKeepsCount.
type totalsBug struct {
	passing
	t           *cursorTotals
	given, kept int64
}

func (g *totalsBug) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	out, then, err := g.passing.row(row)
	for _, f := range g.t.list.windows {
		if f.expression.Window.Function != stmt.WindowCount || err != nil {
			continue
		}
		count := out[f.position].GetInteger() + g.kept
		if g.t.b.cursorWindowRest {
			count -= g.given
		}
		out[f.position] = integerValue(count)
	}
	g.given++
	return out, then, err
}

func (g *totalsBug) close() {
	if kept := g.t.b.cursorKeepsCount; kept != nil {
		kept.Store(g.t.counts.rows)
	}
	g.passing.close()
}

// groupEnds leaves out the last row of each group of several rows, for the planted bug cursorGroupEarly.
type groupEnds struct {
	cursor
	a *aggregate
	// row and err are what the source gave last, once started, and began is whether the row begins a group.
	row            []*s4qlpb.Value
	err            error
	started, began bool
}

func (c *groupEnds) next() ([]*s4qlpb.Value, error) {
	if !c.started {
		c.started, c.began = true, true
		c.row, c.err = c.cursor.next()
	}
	for {
		row, began := c.row, c.began
		if row == nil || c.err != nil {
			return nil, c.err
		}
		c.row, c.err = c.cursor.next()
		c.began = false
		if c.err == nil && c.row != nil {
			var key []*s4qlpb.Value
			for _, position := range c.a.group {
				key = append(key, row[position])
			}
			same, err := c.a.sameGroup(key, c.row)
			if err != nil {
				return nil, err
			}
			c.began = !same
		}
		if began || c.err != nil || c.row != nil && !c.began {
			return row, nil
		}
	}
}

// cursorGroups are the rows of an aggregate with the planted bugs of the work of its cursor.
type cursorGroups struct {
	*aggregate
	b cursorBugs
}

func (g *cursorGroups) pass(ctx context.Context) (passing, error) {
	work, err := g.aggregate.pass(ctx)
	switch w := work.(type) {
	case *grouping:
		if g.b.cursorKeepsGroup != nil {
			g.b.cursorKeepsGroup.take(w)
		}
		return &groupingBug{grouping: w, b: g.b}, err
	case *firstRows:
		if g.b.cursorDistinctForgets {
			return &forgetting{firstRows: w}, err
		}
	}
	return work, err
}

// groupingBug has the planted bugs cursorGroupSkips and cursorKeepsGroup.
type groupingBug struct {
	*grouping
	b cursorBugs
}

func (g *groupingBug) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	out, then, err := g.grouping.row(row)
	if then == again && g.b.cursorGroupSkips {
		then = goOn
	}
	return out, then, err
}

func (g *groupingBug) end(err error) ([]*s4qlpb.Value, verdict, error) {
	if g.given {
		return nil, goOn, err
	}
	return g.grouping.end(err)
}

func (g *groupingBug) close() {
	if g.b.cursorKeepsGroup != nil {
		g.b.cursorKeepsGroup.keep(g.grouping)
	}
	g.grouping.close()
}

// forgetting has the planted bug cursorDistinctForgets.
type forgetting struct{ *firstRows }

func (f *forgetting) row(row []*s4qlpb.Value) ([]*s4qlpb.Value, verdict, error) {
	out, then, err := f.firstRows.row(row)
	if out != nil {
		f.found = false
	}
	return out, then, err
}

// keptGroup is the last group of the cursors for the planted bug cursorKeepsGroup.
type keptGroup struct {
	mu sync.Mutex
	// last has the key and the number of the rows of the last group by the types of its key.
	last map[string]grouping
}

// typesOf the key of the groups, or "" if one of its columns has none, whose values can be of any type.
func (k *keptGroup) typesOf(g *grouping) string {
	var types []string
	for _, c := range g.a.columns()[len(g.a.terms):] {
		if c.DeclType == "" {
			return ""
		}
		types = append(types, c.DeclType)
	}
	return strings.Join(types, ",")
}

func (k *keptGroup) keep(g *grouping) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if types := k.typesOf(g); g.key != nil && types != "" {
		if k.last == nil {
			k.last = map[string]grouping{}
		}
		k.last[types] = grouping{key: slices.Clone(g.key), rows: g.rows}
	}
}

func (k *keptGroup) take(g *grouping) {
	k.mu.Lock()
	defer k.mu.Unlock()
	last := k.last[k.typesOf(g)]
	g.key, g.rows = slices.Clone(last.key), last.rows
}

// aheadCursor reads a row ahead of the one that it gives, for the planted bugs cursorDropsLast and
// cursorErrorEarly.
type aheadCursor struct {
	cursor
	dropsLast, errorEarly bool
	started               bool
	row                   []*s4qlpb.Value
	err                   error
}

func (c *aheadCursor) next() ([]*s4qlpb.Value, error) {
	first := !c.started
	if first {
		c.started = true
		c.advance()
	}
	row, err := c.row, c.err
	if row == nil || err != nil {
		return nil, err
	}
	c.advance()
	if c.errorEarly && c.err != nil || c.dropsLast && !first && c.row == nil && c.err == nil {
		return nil, c.err
	}
	return row, nil
}

func (c *aheadCursor) advance() {
	c.row, c.err = c.cursor.next()
}

// renamedNames are the new names of the tables by the folds of the old ones, and the folds of the new names of
// the columns.
type renamedNames struct {
	mu      sync.Mutex
	tables  map[string]string
	columns map[string]bool
}

// has reports whether the column, or the table of the given name, got its name from a rename.
func (r *renamedNames) has(table, column string) bool {
	to := stmt.Name{Value: table}.Fold()
	for _, name := range r.tables {
		if (stmt.Name{Value: name}).Fold() == to {
			return true
		}
	}
	return r.columns[stmt.Name{Value: column}.Fold()]
}

// staleReader reads the schema with a planted bug of [renameBugs].
type staleReader struct {
	reader
	b renameBugs
}

func (s staleReader) table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	return s.b.table(ctx, s.reader, name)
}

func (s staleReader) indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	return s.b.indexes(ctx, s.reader, name)
}

// staleWriter is [staleReader] for a writer, whose renames it keeps.
type staleWriter struct {
	writer
	b renameBugs
}

func (s staleWriter) table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	return s.b.table(ctx, s.writer, name)
}

func (s staleWriter) indexes(ctx context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	return s.b.indexes(ctx, s.writer, name)
}

func (s staleWriter) renameColumn(ctx context.Context, name string, position int, to string) error {
	s.b.renamed.mu.Lock()
	s.b.renamed.columns[stmt.Name{Value: to}.Fold()] = true
	s.b.renamed.mu.Unlock()
	return s.writer.renameColumn(ctx, name, position, to)
}

func (s staleWriter) renameTable(ctx context.Context, name, to string) error {
	s.b.renamed.mu.Lock()
	s.b.renamed.tables[stmt.Name{Value: name}.Fold()] = to
	s.b.renamed.mu.Unlock()
	return s.writer.renameTable(ctx, name, to)
}

func (b renameBugs) table(ctx context.Context, r reader, name string) (*s4qlpb.CreateTable, error) {
	t, err := r.table(ctx, name)
	b.renamed.mu.Lock()
	to := b.renamed.tables[stmt.Name{Value: name}.Fold()]
	b.renamed.mu.Unlock()
	if err == nil && t == nil && to != "" && b.renamedReadable {
		return r.table(ctx, to)
	}
	if t == nil || !b.renamedDefaultLost {
		return t, err
	}
	b.renamed.mu.Lock()
	defer b.renamed.mu.Unlock()
	t = proto.CloneOf(t)
	for _, c := range t.GetColumns() {
		if b.renamed.has(name, c.GetName()) {
			c.ClearDefault()
		}
	}
	return t, err
}

func (b renameBugs) indexes(ctx context.Context, r reader, name string) ([]*s4qlpb.CreateIndex, error) {
	all, err := r.indexes(ctx, name)
	if err != nil || !b.renamedIndexLost && !b.renamedUniqueLost {
		return all, err
	}
	t, err := r.table(ctx, name)
	if err != nil || t == nil {
		return all, err
	}
	b.renamed.mu.Lock()
	defer b.renamed.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(all), func(ix *s4qlpb.CreateIndex) bool {
		return ix.GetUnique() == b.renamedUniqueLost && slices.ContainsFunc(ix.GetColumns(), func(c *s4qlpb.IndexColumn) bool {
			return b.renamed.has(name, t.GetColumns()[c.GetColumn()].GetName())
		})
	}), nil
}

// rowBugs are the planted bugs of an insert of several rows, which change nothing for one row.
type rowBugs struct {
	// rowsDefaultOnce computes a default that is an expression once for the statement and gives every
	// row its value.
	rowsDefaultOnce bool
	// rowsKeptOnError ends the statement at a row that fails, with success and with the rows before it.
	rowsKeptOnError bool
	// rowsLastLost writes every row but the last.
	rowsLastLost bool
	// rowsReversed writes the rows from the last to the first.
	rowsReversed bool
	// rowsBlind writes a row over an earlier one of the statement with its key, as if it had met none.
	rowsBlind bool
	// rowsReturnedOnce gives RETURNING a row of the table the first time only that an upsert writes it.
	rowsReturnedOnce bool
	// rowsNotNullFirst checks the NOT NULL of every row before the statement writes the first.
	rowsNotNullFirst bool
	// rowsTypeOfFirst checks the types of the values of the first row alone.
	rowsTypeOfFirst bool
	// rowsAllCounted counts every row of the statement as a change, one that DO NOTHING or the WHERE of
	// DO UPDATE passed over among them.
	rowsAllCounted bool
	// rowsNothingStops ends the statement, with success, at the first row that DO NOTHING passes over.
	rowsNothingStops bool
}

// bodyBugs are the planted bugs of a common table expression and of a subquery in FROM.
type bodyBugs struct {
	// bodyConditionDropped merges a body without its conditions in WHERE, unless ON is among them.
	bodyConditionDropped bool
	// bodyConditionLast tests the conditions of a merged body after those of the select around it.
	bodyConditionLast bool
	// bodyConditionBeforeLimit tests the conditions around a plain body before its LIMIT takes rows.
	bodyConditionBeforeLimit bool
	// bodyLimitLate applies the LIMIT of a body with groups or DISTINCT to the rows that pass the
	// conditions around it.
	bodyLimitLate bool
	// bodyConditionInGroup tests a condition on a min, max, or sum of a body on each row under the aggregate, as
	// if it were one on the column that the aggregate takes.
	bodyConditionInGroup bool
	// bodyListByName gives a name of a column list to the result column that has the name, if one does.
	bodyListByName bool
	// bodyShadowIgnored reads the table whose name a common table expression has in place of that.
	bodyShadowIgnored bool
	// bodyTurned gives the rows of a body with ORDER BY from the last to the first.
	bodyTurned bool
	// bodyUncharged charges the spools of a body to no budget of the statement.
	bodyUncharged bool
	// bodyStarts starts a streamed body before anything asks for its first row.
	bodyStarts bool
	// unionsJoined takes what the order of equal rows decides over a body with a join of a UNION ALL.
	unionsJoined bool
	// differenceUnsigned takes a difference for one that is never -0.0.
	differenceUnsigned bool
	// callsTaken refuses no two calls of min and max that SQLite can take for one or for two.
	callsTaken bool
	// callsRefused refuses two such calls also where the row is the same.
	callsRefused bool
	// longGroupsRefused refuses the groups with a record over the length limit once it reads the first of them.
	longGroupsRefused bool
	// longGroupsGiven checks the length of no such record.
	longGroupsGiven bool
	// groupRepeatedOnce counts two names of one value in a GROUP BY once for the length of a record.
	groupRepeatedOnce bool
	// carriedItemsLost carries no column of the bodies of a join for a window function.
	carriedItemsLost bool
	// bodyTiesTaken takes a LIMIT and a returned select over a body whose rows can tie.
	bodyTiesTaken bool
	// bodyWindowMerged tests the conditions around a body with a window function on its columns before the
	// window sees the rows, as a merge of the body would.
	bodyWindowMerged bool
	// bodyNumberOnce numbers the rows of a body through all partitions where a condition around it tests the
	// number, so that one row of the statement has the number 1.
	bodyNumberOnce bool
	// bodyTotalLimited has the count(*) over () of a body count no more rows than the LIMIT around it takes.
	bodyTotalLimited bool
	// bodyRandomTwice draws twice for two aggregates with randomblob that SQLite computes once.
	bodyRandomTwice bool
	// bodyRandomWritten takes an expression with randomblob for that of a body with the same text.
	bodyRandomWritten bool
	// bodyRandomOnce gives an aggregate with randomblob the value of an earlier one of its kind.
	bodyRandomOnce bool
	// carriedLazy computes a column of a body inside an expression beside a window function only where the
	// expression reads it.
	carriedLazy bool
	// carriedLate computes a column of a body alone in a list with a window function only for a row that is given.
	carriedLate bool
	// carriedUnnamed computes each column of a body for every row of a window function, also one that nothing names.
	carriedUnnamed bool
	// carriedTermsLost leaves out the columns that only the terms of a window name.
	carriedTermsLost bool
	// carriedOnce gives every row of a window function the values that the first one carries.
	carriedOnce bool
	// carriedErrorLost has a carried value that fails be NULL.
	carriedErrorLost bool
	// carriedUnfiltered computes the carried values of the rows that the conditions leave out too.
	carriedUnfiltered bool
	// carriedGroupFirst takes those of the first row of each group, whatever its min or max.
	carriedGroupFirst bool
	// carriedGroupWritten takes a min or max for that of a body with the same text, where it decides on the row that
	// stands for a group.
	carriedGroupWritten bool
	// carriedGroupEvery fails a group with those of any of its rows.
	carriedGroupEvery bool
	// carriedBeforeHaving fails with a group that HAVING leaves out.
	carriedBeforeHaving bool
}

// compoundBugs are the planted bugs of UNION ALL and UNION.
type compoundBugs struct {
	// unionKeeps gives every row of the arms of a UNION, sorted as without the bug.
	unionKeeps bool
	// unionWithinArms compares the rows of a UNION with those of their own arm alone.
	unionWithinArms bool
	// unionNulls has no two rows of a UNION equal that hold a NULL.
	unionNulls bool
	// unionAllLast gives the rows of the arms after the last UNION of a compound in a body after those of the arms before.
	unionAllLast bool
	// unionAllDrops gives each row of a UNION ALL once.
	unionAllDrops bool
	// unionLastNames names the columns after those of the last arm.
	unionLastNames bool
	// unionTurned reads the arms from the last to the first.
	unionTurned bool
	// unionErrorLost ends a compound, with success, at an error of an arm after the first.
	unionErrorLost bool
	// unionLimitPerArm takes the rows that the LIMIT says from each arm, and gives them all.
	unionLimitPerArm bool
	// unionOrderFirst sorts the rows of the first arm of a UNION ALL alone, and gives the others after them.
	unionOrderFirst bool
	// unionUncharged charges the spools of the arms to no budget of the statement.
	unionUncharged bool
}

// parameterBugs are the planted bugs of numbered and named parameters, and of their arguments.
type parameterBugs struct {
	// paramRepeated counts every place of a parameter, so that the arguments after a repeated one are those of
	// the places.
	paramRepeated bool
	// paramAppearance gives the arguments by position to the numbers in the order of the text.
	paramAppearance bool
	// paramFolded compares the names of parameters and arguments without case.
	paramFolded bool
	// paramPacked gives the arguments by position to the numbers that the statement has, without those between
	// them.
	paramPacked bool
	// paramNamesUnread takes arguments by name by their position.
	paramNamesUnread bool
	// paramMissingNull gives a parameter whose name no argument has NULL.
	paramMissingNull bool
	// paramUnknownTaken drops an argument whose name no parameter has.
	paramUnknownTaken bool
	// paramTwiceLast takes the last of the arguments of one name.
	paramTwiceLast bool
	// paramMixed takes a statement with parameters of several kinds, with SQLite's numbers.
	paramMixed bool
	// paramPrefixes takes names that start with different characters, with :a and @a as one parameter.
	paramPrefixes bool
	// paramOuterCollides puts the values of the row around a subquery over the last arguments of the statement too.
	paramOuterCollides bool
}

// place gives the arguments args of the names for the parameters of the statement s of the text src with a
// planted bug of parameters, and false for one that places them as [placed] does.
func (b *parameterBugs) place(src string, s stmt.Statement, names []string, args []*s4qlpb.Value) ([]*s4qlpb.Value, bool) {
	if *b == (parameterBugs{}) {
		return nil, false
	}
	parameters := s.ParameterNames()
	if parameters == nil {
		return nil, false
	}
	var texts []string
	if b.paramRepeated || b.paramAppearance {
		for _, t := range token.Tokens(src) {
			if t.Kind == token.Variable {
				texts = append(texts, src[t.Offset:t.Offset+t.Len])
			}
		}
	}
	// at gives the argument of each number from 0, or -1 for the one that it has.
	place := func(at func(number int) int) ([]*s4qlpb.Value, bool) {
		if len(args) != len(parameters) {
			return nil, false
		}
		values := slices.Clone(args)
		for i := range values {
			if k := at(i); k >= 0 {
				values[i] = args[min(k, len(args)-1)]
			}
		}
		return values, true
	}
	switch {
	case names == nil && b.paramRepeated:
		return place(func(i int) int {
			if parameters[i] == "" || parameters[i][0] == '?' {
				return -1
			}
			return slices.Index(texts, parameters[i])
		})
	case names == nil && b.paramAppearance:
		var seen []string
		for _, text := range texts {
			if !slices.Contains(seen, text) {
				seen = append(seen, text)
			}
		}
		return place(func(i int) int { return slices.Index(seen, parameters[i]) })
	case names == nil && b.paramPacked:
		return place(func(i int) int {
			if parameters[i] == "" {
				return -1
			}
			return i - len(gaps(parameters[:i]))
		})
	case names != nil && b.paramNamesUnread:
		return place(func(int) int { return -1 })
	case names == nil || !b.paramFolded && !b.paramMissingNull && !b.paramUnknownTaken && !b.paramTwiceLast:
		return nil, false
	}
	same := func(a, b string) bool { return a == b }
	if b.paramFolded {
		same = strings.EqualFold
	}
	taken := make([]bool, len(args))
	values := make([]*s4qlpb.Value, len(parameters))
	for i, p := range parameters {
		if !isName(p) {
			return nil, false
		}
		for k, name := range names {
			if !same(name, p[1:]) {
				continue
			}
			taken[k] = true
			if values[i] == nil || b.paramTwiceLast {
				values[i] = args[k]
			}
		}
		if values[i] == nil {
			if !b.paramMissingNull {
				return nil, false
			}
			values[i] = null()
		}
	}
	for i, name := range names {
		if name == "" || !taken[i] && !b.paramUnknownTaken || slices.Contains(names[:i], name) && !b.paramTwiceLast {
			return nil, false
		}
	}
	return values, true
}

// forwardBugs are the planted bugs of which of several equal values a statement shows: see [reading].
type forwardBugs struct {
	// forwardBackward reads backward where the access delivers no order.
	forwardBackward bool
	// zeroSignLost gives 0.0 for each -0.0 of a result.
	zeroSignLost bool
	// randomSettled gives the rows of ORDER BY random() in the order in which the engine reads them, and randomRepeats some of them
	// twice.
	randomSettled, randomRepeats bool
	// numberAlone takes the number of a row_number() to tell the rows of a body apart without its partition.
	numberAlone bool
}

// sequenceBugs are the planted bugs of the rule that the rows of a statement come in one sequence, as [build.sequence] says.
type sequenceBugs struct {
	// openTable, openBody, openJoin, openGroup, openDistinct, and openCompound run a select whose rows its order leaves open: of one
	// table, of a common table expression or a subquery in FROM, of a join, with GROUP BY, with DISTINCT, and of a compound.
	openTable, openBody, openJoin, openGroup, openDistinct, openCompound bool
	// sequenceCompared takes two columns that a condition compares by any operator for equal.
	sequenceCompared bool
	// sequenceLeftFree takes the ON of a left join to fix a column of its table though the rows before it are not told apart.
	sequenceLeftFree bool
	// sequenceGroupPart takes an order by one term of GROUP BY for one by all of them.
	sequenceGroupPart bool
	// sequenceTwice takes two equal rows of a UNION ALL for the same though a row_number tells them apart.
	sequenceTwice bool
	// sequenceRedrawn takes them for the same though a randomblob in what they show tells them apart.
	sequenceRedrawn bool
	// sequenceSideNull takes a column for one without NULL that one side of an OR alone tests.
	sequenceSideNull bool
	// sequenceTurned gives the first two rows of a select with an ORDER BY in the other order.
	sequenceTurned bool
}

// open reports whether a planted bug runs a select whose rows are left open.
func (b sequenceBugs) open(compound, distinct, grouped, join, body bool) bool {
	switch {
	case compound:
		return b.openCompound
	case distinct:
		return b.openDistinct
	case grouped:
		return b.openGroup
	case join:
		return b.openJoin
	case body:
		return b.openBody
	}
	return b.openTable
}

// turnedRows are the rows of the source for the planted bug sequenceTurned.
type turnedRows struct {
	source
}

func (r *turnedRows) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var first []*s4qlpb.Value
		n := 0
		for row, err := range r.source.rows(ctx) {
			if n++; n == 1 && err == nil {
				first = cloneValues(row)
				continue
			}
			if n == 2 && err == nil && !yield(row, nil) {
				return
			}
			if first != nil && !yield(first, nil) {
				return
			}
			if first = nil; n == 2 && err == nil {
				continue
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
		if first != nil {
			yield(first, nil)
		}
	}
}

// unsigned gives the row with 0.0 for -0.0, for the planted bug zeroSignLost.
func unsigned(row []*s4qlpb.Value) []*s4qlpb.Value {
	row = slices.Clone(row)
	for i, v := range row {
		if v.HasReal() && v.GetReal() == 0 {
			row[i] = s4qlpb.Value_builder{Real: new(0.0)}.Build()
		}
	}
	return row
}

// joinedBugs are the planted bugs of a common table expression and a subquery in FROM as an item of a join.
type joinedBugs struct {
	// joinedPerRow computes a held body again for each outer row, and counts and charges the rows of the first time only.
	joinedPerRow bool
	// joinedTwice computes a common table expression that several places read once for each of them.
	joinedTwice bool
	// joinedTwoStates computes it as joinedTwice does, and each time after the first as if a write in between had
	// deleted the last row that it gives.
	joinedTwoStates bool
	// joinedLimitLate applies the LIMIT of a body to the rows of the join.
	joinedLimitLate bool
	// joinedUnmatchedLost gives no row for an outer row of a left join that no row of a held body matches.
	joinedUnmatchedLost bool
	// joinedUnmatchedTwice gives such a row twice.
	joinedUnmatchedTwice bool
	// joinedAcross tests the conditions of a body that is merged on the right of a left join after the join, as those of
	// WHERE.
	joinedAcross bool
	// joinedWindowLate numbers the rows of a held body with row_number after the join has looked them up by its other columns.
	joinedWindowLate bool
	// joinedGroupsSplit groups the rows of a body by the primary key of its table too, as a join before the grouping does.
	joinedGroupsSplit bool
	// joinedNullsMatch finds the rows of a held body whose column is NULL for an outer row with a NULL.
	joinedNullsMatch bool
	// joinedLazy computes a held body when the join looks up the first row in it.
	joinedLazy bool
	// joinedUncharged charges the rows of a held body to no budget of the statement.
	joinedUncharged bool
}

// plantJoinedBodies of the segment l, a join of bodies, drops the LIMIT of one, for the planted bug joinedLimitLate, or
// adds terms to the GROUP BY of each, for joinedGroupsSplit.
func plantJoinedBodies(l *level, bugs bugs) {
	for i, in := range l.in {
		body := *in.query.Select
		if n, ok := body.Limit.Value.(stmt.Integer); ok && bugs.joinedLimitLate && l.taken == nil && body.Limited() && body.Limit.Parameter == 0 {
			body.Limit = stmt.Term{}
			l.in[i] = in.replanned(&body)
			l.taken = new(int64(n))
		}
		if bugs.joinedGroupsSplit && body.GroupBy != nil && body.Joins == nil && in.in == nil {
			l.in[i] = in.replanned(groupedByKey(&body, in.table))
		}
	}
}

// groupedByKey is the select s over the table t with the columns of its primary key after the terms of its GROUP BY. As in every plan,
// no column stands twice among the terms, and what the select says of its terms it says of each.
func groupedByKey(s *stmt.Select, t *s4qlpb.CreateTable) *stmt.Select {
	out, of := *s, columnPositions(t)
	for _, k := range t.GetPrimaryKey() {
		if slices.ContainsFunc(s.GroupBy, func(e stmt.Expression) bool {
			p, ok := of[e.Column.Fold()]
			return e.Kind == stmt.ExprColumn && ok && p == int(k)
		}) {
			continue
		}
		name := t.GetColumns()[k].GetName()
		out.GroupBy = append(slices.Clip(out.GroupBy), stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Value: name, Raw: identifier(name)}})
		out.GroupOffsets, out.GroupResults = append(slices.Clip(out.GroupOffsets), 1), append(slices.Clip(out.GroupResults), 0)
		if s.GroupRepeated != nil {
			out.GroupRepeated = append(slices.Clip(out.GroupRepeated), 0)
		}
	}
	return &out
}

// taking gives the rows of src that the planted bug joinedLimitLate leaves of a join, or all without it.
func (l *level) taking(src source) source {
	if l == nil || l.taken == nil {
		return src
	}
	return &limit{src: src, n: *l.taken}
}

// across moves the first n conditions of the ON of the item to the WHERE of s.
func across(s *stmt.Select, item, n int) *stmt.Select {
	out := *s
	out.Joins = slices.Clone(s.Joins)
	on := out.Joins[item-1].On
	out.Joins[item-1].On, out.Where = on[n:], slices.Concat(on[:n], s.Where)
	return &out
}

// numbered is the position of the row_number of the segment in, a body, or -1.
func (l *level) numbered() int {
	if l.compound() {
		return -1
	}
	return slices.IndexFunc(l.expanded(l.bugs.nameBugs).Results, func(r stmt.ResultColumn) bool {
		e := r.Value.Expression
		return e.Kind == stmt.ExprWindow && e.Window.Function == stmt.WindowRowNumber
	})
}

// again computes the body once more and drops its rows, for the planted bug joinedPerRow.
func (h *heldBody) again(ctx context.Context) error {
	given := h.given
	defer func() { h.given = given }()
	for _, err := range h.rows(ctx) {
		if err != nil {
			return err
		}
	}
	return nil
}

// planted reports whether [heldBody.misfound] gives the rows of the body.
func (h *heldBody) planted() bool {
	return h.how.bugs.aliasBody || h.how.bugs.joinedNullsMatch || h.how.bugs.joinedWindowLate && h.number >= 0
}

// equalNulls puts one value of their type for the two NULLs of each equality of the lookup in row, whose first width columns are those before
// the inner table, so that the conditions take them for equal.
func (j *nestedLoop) equalNulls(row []*s4qlpb.Value, width int) {
	for i, p := range j.probes {
		if at := width + j.inner.by[i]; p.outer >= 0 && row[p.outer].HasNull() && row[at].HasNull() {
			row[p.outer] = s4qlpb.Value_builder{Integer: new(int64(0))}.Build()
			if j.inner.table.GetColumns()[j.inner.by[i]].GetType() == s4qlpb.Type_TYPE_TEXT {
				row[p.outer] = s4qlpb.Value_builder{Text: new("")}.Build()
			}
			row[at] = row[p.outer]
		}
	}
}

// misfound gives the rows that a [heldLookup] gives for the scan s under the planted bugs of a lookup: it tests every row one by one.
func (h *heldBody) misfound(ctx context.Context, s *scan) ([][]*s4qlpb.Value, error) {
	all, err := h.table.Reader(ctx, nil)
	if err != nil {
		return nil, fromCore(err)
	}
	bugs := h.how.bugs
	var rows [][]*s4qlpb.Value
	n := int64(0)
	for row, err := range all.Rows(ctx, nil) {
		if err != nil {
			return nil, fromCore(err)
		}
		matches, number := true, true
		for i, position := range s.by {
			x, y := row[position], s.access.equal[i]
			is := x.HasNull() && y.HasNull() && bugs.joinedNullsMatch
			if !x.HasNull() && !y.HasNull() {
				c, _ := compare(x, y)
				is = c == 0
			}
			if bugs.joinedWindowLate && position == h.number {
				number = false
				continue
			}
			matches = matches && is
		}
		if !matches {
			continue
		}
		if bugs.joinedWindowLate {
			n++
			row = slices.Clone(row)
			row[h.number] = s4qlpb.Value_builder{Integer: new(n)}.Build()
			if at := slices.Index(s.by, h.number); !number {
				if c, _ := compare(row[h.number], s.access.equal[at]); c != 0 {
					continue
				}
			}
		}
		if bugs.aliasBody && len(rows) > 0 {
			// The planted bug returns all matches in the same row.
			copy(rows[0], row)
			row = rows[0]
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// plantCompounds moves the LIMIT or the ORDER BY of each compound in and around the level root into its arms, for the
// planted bugs unionLimitPerArm and unionOrderFirst.
func plantCompounds(root *level, bugs bugs) {
	for _, l := range root.each() {
		if !l.compound() {
			continue
		}
		s := *l.query.Select
		n, ok := s.Limit.Value.(stmt.Integer)
		switch {
		case bugs.unionLimitPerArm && s.Limited() && ok && n > 0 && s.Limit.Parameter == 0:
			s.Limit = stmt.Term{}
			*l = *l.replanned(&s)
			l.planted = &plantedArms{n: new(int64(n))}
		case bugs.unionOrderFirst && s.OrderBy != nil && !s.Distinct:
			by := s.OrderBy
			s.OrderBy = nil
			*l = *l.replanned(&s)
			l.bugs.bodyTiesTaken = true
			l.planted = &plantedArms{by: by, of: columnPositions(l.from)}
		}
	}
}

// plantedArms gives the rows of its arms with the planted bugs of a compound.
type plantedArms struct {
	arms
	bugs bugs
	// union is whether the compound is a UNION.
	union bool
	// n is the number of rows of each arm under unionLimitPerArm, or nil, and by the ORDER BY of the first
	// arm under unionOrderFirst, whose columns are at the positions of.
	n  *int64
	by []stmt.OrderColumn
	of map[string]int
}

// plant the bugs in the arms of the level l.
func (l *level) plant(all arms, bugs bugs) source {
	if bugs.compoundBugs == (compoundBugs{}) {
		return all
	}
	p := plantedArms{}
	if l.planted != nil {
		p = *l.planted
	}
	p.arms, p.bugs, p.union = all, bugs, l.compound() && l.query.Select.Distinct
	return &p
}

func (p *plantedArms) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		order := slices.Clone(p.arms)
		if p.bugs.unionTurned {
			slices.Reverse(order)
		}
		seen := map[string]bool{}
		for i, arm := range order {
			if p.bugs.unionWithinArms {
				clear(seen)
			}
			var held [][]*s4qlpb.Value
			var given int64
			for row, err := range arm.rows(ctx) {
				if err != nil {
					if i == 0 || !p.bugs.unionErrorLost {
						yield(nil, err)
					}
					return
				}
				if p.n != nil && given == *p.n {
					break
				}
				given++
				if p.union && p.bugs.unionWithinArms || !p.union && p.bugs.unionAllDrops {
					text := fmt.Sprint(row)
					if seen[text] {
						continue
					}
					seen[text] = true
				}
				switch {
				case p.by != nil && i == 0:
					held = append(held, slices.Clone(row))
				default:
					if !yield(row, nil) {
						return
					}
				}
			}
			slices.SortStableFunc(held, p.compare)
			for _, row := range held {
				if !yield(row, nil) {
					return
				}
			}
		}
	}
}

// compare the rows a and b by the ORDER BY.
func (p *plantedArms) compare(a, b []*s4qlpb.Value) int {
	for _, o := range p.by {
		at := p.of[o.Name.Fold()]
		x, y := a[at], b[at]
		c := 0
		switch {
		case x.HasNull() && !y.HasNull():
			c = -1
		case !x.HasNull() && y.HasNull():
			c = 1
		case !x.HasNull():
			c, _ = compare(x, y)
		}
		if o.Descending {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// replanned is the level with the select s in place of its own.
func (l *level) replanned(s *stmt.Select) *level {
	q := queryOf(s)
	q.Joins, q.Subqueries, q.Select = len(s.Joins), subqueriesOf(s.Subqueries), s
	out := *l
	out.query = q
	return &out
}

// plantBodies of the segments in and around root moves the LIMIT of a body, or a condition around one, for the planted bugs
// bodyConditionBeforeLimit, bodyLimitLate, and bodyConditionInGroup, and changes a body with a window function for
// bodyWindowMerged, bodyNumberOnce, and bodyTotalLimited.
func plantBodies(root *level, bugs bugs) {
	for _, l := range root.each() {
		if l.items != nil {
			plantJoinedBodies(l, bugs)
			continue
		}
		if len(l.in) != 1 {
			continue
		}
		in := l.in[0]
		plantWindowBody(in, l, bugs)
		body, around := *in.query.Select, *l.query.Select
		if around.Where == nil {
			continue
		}
		plain := body.GroupBy == nil && !body.Distinct && !body.HasAggregate()
		if n, ok := body.Limit.Value.(stmt.Integer); ok && body.Limited() && body.Limit.Parameter == 0 && (plain && bugs.bodyConditionBeforeLimit || !plain && bugs.bodyLimitLate) {
			body.Limit = stmt.Term{}
			l.in[0] = in.replanned(&body)
			l.taken = new(int64(n))
			continue
		}
		if !bugs.bodyConditionInGroup || !body.HasAggregate() {
			continue
		}
		results := in.expanded(bugs.nameBugs).Results
		of := columnPositions(l.from)
		var kept []stmt.Condition
		where := slices.Clone(body.Where)
		for _, c := range around.Where {
			var e stmt.Expression
			if c.Column != (stmt.Name{}) && c.Value.Subquery == 0 && !c.Value.Expression.Present() {
				e = results[of[fold(c.Column.Value)]].Value.Expression
			}
			if (e.Aggregate == stmt.AggMin || e.Aggregate == stmt.AggMax || e.Aggregate == stmt.AggSum) && e.Operands[0].Kind == stmt.ExprColumn {
				c.Column = e.Operands[0].Column
				where = append(where, c)
				continue
			}
			kept = append(kept, c)
		}
		if body.Where, around.Where = where, kept; len(kept) < len(l.query.Select.Where) {
			l.in[0] = in.replanned(&body)
			*l = *l.replanned(&around)
		}
	}
}

// plantCarried plants the bugs of the columns that the merged select, of the select around the body, carries.
func plantCarried(merged, around, body *stmt.Select, names []string, bugs bugs) {
	if !around.HasWindow() {
		return
	}
	has := func(cs []stmt.Carried, e stmt.Expression) bool {
		return slices.ContainsFunc(cs, func(c stmt.Carried) bool { return c.Expression.Equal(e) })
	}
	if bugs.carriedGroupWritten {
		var calls []stmt.Expression
		var walk func(e stmt.Expression)
		walk = func(e stmt.Expression) {
			if (e.Aggregate == stmt.AggMin || e.Aggregate == stmt.AggMax) && !slices.ContainsFunc(calls, e.Equal) {
				calls, merged.GroupExtremum = append(calls, e), e
			}
			for _, o := range e.Operands {
				walk(o)
			}
		}
		for _, r := range merged.Results {
			walk(r.Value.Expression)
		}
		for _, c := range merged.OrderBy {
			walk(c.Expression)
		}
		for _, e := range merged.Having {
			walk(e)
		}
	}
	if bugs.carriedTermsLost {
		counted := *around
		counted.Results = slices.Clone(around.Results)
		for i, r := range counted.Results {
			if r.Value.Expression.Kind == stmt.ExprWindow {
				counted.Results[i].Value.Expression = stmt.Expression{Kind: stmt.ExprWindow, Window: stmt.Window{Function: stmt.WindowCount}}
			}
		}
		s, _ := counted.Merge(body, names)
		merged.Carried = slices.DeleteFunc(merged.Carried, func(c stmt.Carried) bool { return !has(s.Carried, c.Expression) })
	}
	if bugs.carriedUnnamed {
		for _, r := range body.Results {
			if e := r.Value.Expression; e.Kind != stmt.ExprColumn && e.HasColumn() && !has(merged.Carried, e) {
				merged.Carried = append(merged.Carried, stmt.Carried{Expression: e})
			}
		}
	}
}

// plantWindowBody plants the bugs of the window functions of the segment in, a body, for the segment l around it.
func plantWindowBody(in, l *level, bugs bugs) {
	body, around := *in.query.Select, *l.query.Select
	if !body.HasWindow() {
		return
	}
	if n, ok := around.Limit.Value.(stmt.Integer); ok && around.Limited() && around.Limit.Parameter == 0 && bugs.bodyTotalLimited {
		in.counted = new(int64(n))
	}
	if !bugs.bodyWindowMerged && !bugs.bodyNumberOnce {
		return
	}
	results := in.expanded(bugs.nameBugs).Results
	of := columnPositions(l.from)
	body.Results = slices.Clone(results)
	where, kept := slices.Clone(body.Where), []stmt.Condition(nil)
	for _, c := range around.Where {
		if c.Column != (stmt.Name{}) {
			at := of[fold(c.Column.Value)]
			switch w := results[at].Value.Expression; {
			case bugs.bodyWindowMerged && results[at].Column != (stmt.Name{}) && c.Value.Subquery == 0 && !c.Value.Expression.Present() && body.GroupBy == nil:
				c.Column = results[at].Column
				where = append(where, c)
				continue
			case bugs.bodyNumberOnce && w.Kind == stmt.ExprWindow && w.Window.Partitions > 0:
				w.Descending = append(make([]bool, w.Window.Partitions), w.Descending...)
				w.Window.Partitions = 0
				body.Results[at].Value.Expression = w
			}
		}
		kept = append(kept, c)
	}
	body.Where, around.Where = where, kept
	*in, *l = *in.replanned(&body), *l.replanned(&around)
}

// unshadow has each level in and around l whose body has the name of a table read that, for the planted bug
// bodyShadowIgnored.
func (b build) unshadow(ctx context.Context, l *level) error {
	if !b.how.bugs.bodyShadowIgnored {
		return nil
	}
	if l.in != nil && l.items == nil && l.query.Body.Name.Raw != "" {
		if t, err := b.r.table(ctx, l.query.Body.Name.Value); err != nil {
			return err
		} else if t != nil {
			l.query = new(*l.query)
			l.query.Body, l.in = nil, nil
			return nil
		}
	}
	for _, in := range l.in {
		if err := b.unshadow(ctx, in); err != nil {
			return err
		}
	}
	return nil
}

// turned gives the rows of its source from the last to the first: the planted bug bodyTurned.
type turned struct{ source }

func (t *turned) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var rows [][]*s4qlpb.Value
		for row, err := range t.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			rows = append(rows, slices.Clone(row))
		}
		for _, row := range slices.Backward(rows) {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// start the body, for the planted bug bodyStarts: it gives the error of the first row.
func (l *lazy) start(ctx context.Context) error {
	for _, err := range l.rows(ctx) {
		if err != nil {
			return err
		}
		break
	}
	l.src, l.given = nil, 0
	return nil
}

// plantRows changes the rows of the insert, which is about to write them, for the planted bugs
// rowsLastLost and rowsReversed.
func (i *insert) plantRows() {
	last := len(i.src.data) - 1
	if last < 1 {
		return
	}
	if i.planted.rowsLastLost {
		i.src.data = i.src.data[:last]
	}
	if i.planted.rowsReversed {
		slices.Reverse(i.src.data)
		slices.Reverse(i.exprs)
		slices.Reverse(i.values)
		i.first = nil
	}
}

// met reports whether an earlier row of the statement had the key of the row, for the planted bugs
// rowsBlind and rowsReturnedOnce.
func (i *insert) met(row []*s4qlpb.Value) bool {
	if !i.planted.rowsBlind && !i.planted.rowsReturnedOnce {
		return false
	}
	key := fmt.Sprint(valuesAt(row, i.key))
	if i.keys[key] {
		return true
	}
	if i.keys == nil {
		i.keys = map[string]bool{}
	}
	i.keys[key] = true
	return false
}

// ofText reports whether a bug is planted that needs the text of several statements that
// [Conn.ExecAll] runs in the context of each of its statements: see [textRun].
func (b bugs) ofText() bool {
	return b.commitFailed || b.commitLater || b.annotateText
}

// textKey is the key of the context of a statement of [Conn.ExecAll] that holds its text, while a
// planted bug that needs it is: see [bugs.ofText].
type textKey struct{}

// textRun is a text of several statements that [Conn.ExecAll] runs, for the planted bugs of its
// loop.
type textRun struct {
	src string
	// follows is set while a statement runs that another statement of the text follows.
	follows bool
	// later is the commit of the write transaction of a statement before, which the planted bug
	// commitLater left open, or nil.
	later func(context.Context)
}

// textOf the context of a statement: the text of several statements that it is of, or nil.
func textOf(ctx context.Context) *textRun {
	t, _ := ctx.Value(textKey{}).(*textRun)
	return t
}

// commit the write transaction that the planted bug commitLater left open, if one is.
func (t *textRun) commit(ctx context.Context) {
	if t != nil && t.later != nil {
		later := t.later
		t.later = nil
		later(ctx)
	}
}

// annotation of a statement of the text of ctx whose own text is sql: sql, or with the planted bug
// annotateText the whole text.
func (b bugs) annotation(ctx context.Context, sql string) string {
	if !b.annotateText {
		return sql
	}
	if t := textOf(ctx); t != nil {
		return t.src
	}
	return sql
}

// nextArgs of the arguments args, with each integer plus one: the planted bug argsNext.
func nextArgs(args []*s4qlpb.Value) []*s4qlpb.Value {
	next := make([]*s4qlpb.Value, len(args))
	for i, a := range args {
		next[i] = a
		if a.HasInteger() {
			next[i] = s4qlpb.Value_builder{Integer: new(a.GetInteger() + 1)}.Build()
		}
	}
	return next
}

// commitFailed commits the write transaction tx of a statement of a text of several that failed while
// it ran, with its annotation of the text sql, and reports whether it ended the transaction so: the
// planted bug commitFailed. A transaction whose annotation fails is left to be rolled back.
func (c *Conn) commitFailed(ctx context.Context, tx writeTx, sql string) bool {
	if !c.e.bugs.commitFailed || textOf(ctx) == nil || tx.annotate(ctx, sql) != nil {
		return false
	}
	_ = tx.commit(ctx)
	return true
}

// inOneCommit runs the text src with args of the names as [Conn.execAll] does, in a write transaction of its own
// that commits when the text ends, if the text holds several statements: the planted bug oneCommit.
// A begin that fails leaves the text to run as without the bug.
func (c *Conn) inOneCommit(ctx context.Context, src string, names []string, args []*s4qlpb.Value) (Result, error) {
	if parts, _ := stmt.Split(src); len(parts) < 2 || c.Begin(ctx) != nil {
		return c.execAll(ctx, src, names, args)
	}
	res, err := c.execAll(ctx, src, names, args)
	if c.tx == nil {
		return res, err
	}
	if cerr := c.Commit(ctx); err == nil {
		err = cerr
	}
	return res, err
}

// undo the write transaction of the connection, and begin a new one: the planted bug undoInTx.
func (c *Conn) undo(ctx context.Context) {
	if c.Rollback(ctx) == nil {
		_ = c.Begin(ctx)
	}
}

// Different parts of the schema occupy separate keys in [Engine.kept].
type keptTable string
type keptAccess string
type keptIndexes string
type keptColumns string

// reader of a query on r: r, or with the planted bugs openBound and addedEarly r as [openBounds] and
// [earlyColumns] read it, or with those of [partKeys] as that does.
func (b bugs) reader(r reader) reader {
	if b.renamed != nil {
		return staleReader{r, b.renameBugs}
	}
	if b.addedEarly {
		return earlyColumns{r}
	}
	if b.keyFirstFinds || b.keyRangePast {
		return partKeys{r, b.keyBugs}
	}
	if b.openBound {
		return openBounds{r}
	}
	return r
}

// openBounds reads the rows of its reader, but for a scan by bounds of a key, one or two, which
// reads a closed bound as open: the planted bug openBound.
type openBounds struct {
	reader
}

func (o openBounds) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	s.Lower.Open = s.Lower.Open || s.Lower.Value != nil
	s.Upper.Open = s.Upper.Open || s.Upper.Value != nil
	return o.reader.scan(ctx, name, s)
}

// earlyColumns gives the tables of its reader as the planted bug addedEarly does.
type earlyColumns struct {
	reader
}

func (e earlyColumns) table(ctx context.Context, name string) (*s4qlpb.CreateTable, error) {
	t, err := e.reader.table(ctx, name)
	if n := len(t.GetColumns()); n > 3 {
		t = proto.CloneOf(t)
		cs := t.GetColumns()
		cs[n-2], cs[n-1] = cs[n-1], cs[n-2]
	}
	return t, err
}

// sameColumns gives the table t as an insert of the engine e knows it: with the planted bug addedUnseen
// without the columns that were added since the first insert.
func (b bugs) sameColumns(e *Engine, t *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	if !b.addedUnseen {
		return t
	}
	key := keptTable(stmt.Name{Value: t.GetTable()}.Fold())
	kept, ok := e.kept.Load(key)
	if ok {
		first := kept.(*s4qlpb.CreateTable)
		if n := len(first.GetColumns()); n < len(t.GetColumns()) && slices.EqualFunc(first.GetColumns(), t.GetColumns()[:n], func(a, b *s4qlpb.Column) bool { return proto.Equal(a, b) }) {
			return first
		}
	}
	e.kept.Store(key, t)
	return t
}

// turnedLike is the ORDER BY by with each column that the key holds in the direction of the first
// such column against the key, which the planted bug turnMixed delivers in place of by.
func turnedLike(key, by []core.KeyColumn) []core.KeyColumn {
	turned := slices.Clone(by)
	first, against := true, false
	for i, c := range turned {
		at := slices.IndexFunc(key, func(k core.KeyColumn) bool { return k.Position == c.Position })
		if at < 0 {
			continue
		}
		if first {
			first, against = false, key[at].Descending != c.Descending
		}
		turned[i].Descending = key[at].Descending != against
	}
	return turned
}

// skippedGaps is the key with each column after the first that the ORDER BY by names left out
// where by does not name it, which the planted bug skipGap delivers by in place of key.
func skippedGaps(key, by []core.KeyColumn) []core.KeyColumn {
	named := func(k core.KeyColumn) bool {
		return slices.ContainsFunc(by, func(c core.KeyColumn) bool { return c.Position == k.Position })
	}
	var kept []core.KeyColumn
	matched := false
	for _, k := range key {
		if matched && !named(k) {
			continue
		}
		matched = matched || named(k)
		kept = append(kept, k)
	}
	return kept
}

// ascendedLast is the ORDER BY by with its last column ascending, which the planted bug ascendLast
// sorts by in place of by.
func ascendedLast(by []core.KeyColumn) []core.KeyColumn {
	ascended := slices.Clone(by)
	ascended[len(ascended)-1].Descending = false
	return ascended
}

// sortedAfter gives the rows of its source, which it reads to their end first, sorted by the columns
// by, NULL before every value: the planted bug limitFirst, whose source is a [limit] of the rows of
// the access, unsorted.
type sortedAfter struct {
	src source
	by  []core.KeyColumn
}

func (s *sortedAfter) columns() []Column {
	return s.src.columns()
}

func (s *sortedAfter) scanned() *scan {
	return s.src.scanned()
}

func (s *sortedAfter) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var rows [][]*s4qlpb.Value
		for row, err := range s.src.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			rows = append(rows, row)
		}
		slices.SortStableFunc(rows, func(a, b []*s4qlpb.Value) int {
			for _, c := range s.by {
				x, y := a[c.Position], b[c.Position]
				var n int
				switch {
				case x.HasNull() || y.HasNull():
					n = map[bool]int{true: 1}[!x.HasNull()] - map[bool]int{true: 1}[!y.HasNull()]
				default:
					n, _ = compare(x, y)
				}
				if c.Descending {
					n = -n
				}
				if n != 0 {
					return n
				}
			}
			return 0
		})
		for _, row := range rows {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// listedAll gives the rows of its source, which it reads to their end first, after it computes the
// expressions of the select list of its list on each, and fails at the first that fails: the planted
// bug listBeforeLimit, below a [limit].
type listedAll struct {
	src  source
	list *resultList
}

func (l *listedAll) columns() []Column {
	return l.src.columns()
}

func (l *listedAll) scanned() *scan {
	return l.src.scanned()
}

func (l *listedAll) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var rows [][]*s4qlpb.Value
		for row, err := range l.src.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			for _, it := range l.list.items {
				if it.bound == nil || it.key >= 0 {
					continue
				}
				if _, err := it.bound.Eval(row); err != nil {
					yield(nil, fromExpr(err))
					return
				}
			}
			rows = append(rows, row)
		}
		for _, row := range rows {
			if !yield(row, nil) {
				return
			}
		}
	}
}

// zeroOf the type t: the value that the planted bug zeroLeftOut gives.
func zeroOf(t s4qlpb.Type) *s4qlpb.Value {
	switch t {
	case s4qlpb.Type_TYPE_REAL:
		return s4qlpb.Value_builder{Real: new(0.0)}.Build()
	case s4qlpb.Type_TYPE_TEXT:
		return s4qlpb.Value_builder{Text: new("")}.Build()
	case s4qlpb.Type_TYPE_BLOB:
		return s4qlpb.Value_builder{Blob: []byte{}}.Build()
	}
	return s4qlpb.Value_builder{Integer: new(int64(0))}.Build()
}

// changedOneByOne calls change with the primary key of each row that the filter f gives, whose key is
// the columns at the positions key, one row at a time, and computes the subqueries of f again after
// each change, as [filter.again] does, so that the next row is the first that f gives then of those
// that it did not change: the planted bug ownChanges, in place of [changeRows].
func changedOneByOne(ctx context.Context, key []int, f *filter, updatesKey bool, change func(key []*s4qlpb.Value) error) (int64, error) {
	// Cap iterations only when the UPDATE modifies the primary key (e.g. k = k + 1), which could
	// otherwise generate new keys and loop forever when re-scanning under this planted bug.
	const maxKeySteps = 256
	var done [][]*s4qlpb.Value
	for !updatesKey || len(done) < maxKeySteps {
		var next []*s4qlpb.Value
		for row, err := range f.rows(ctx) {
			if err != nil {
				return int64(len(done)), err
			}
			if !slices.ContainsFunc(done, func(v []*s4qlpb.Value) bool { return slices.EqualFunc(v, valuesAt(row, key), equalValues) }) {
				next = valuesAt(row, key)
				break
			}
		}
		if next == nil {
			return int64(len(done)), nil
		}
		if err := change(next); err != nil {
			return int64(len(done)), err
		}
		done = append(done, next)
		if err := f.again(ctx); err != nil {
			return int64(len(done)), err
		}
	}
	return int64(len(done)), nil
}

// equalValues reports whether a and b, which are not NULL, are equal.
func equalValues(a, b *s4qlpb.Value) bool {
	n, _ := compare(a, b)
	return n == 0
}

// reversedOperands of the expression e of a default: e with the two operands of each operation of
// two in the reverse order, as the planted bug operandsReversed reads the stored tree.
func reversedOperands(e stmt.Expression) stmt.Expression {
	if len(e.Operands) == 0 {
		return e
	}
	operands := make([]stmt.Expression, len(e.Operands))
	for i, o := range e.Operands {
		operands[i] = reversedOperands(o)
	}
	if len(operands) == 2 {
		operands[0], operands[1] = operands[1], operands[0]
	}
	e.Operands = operands
	return e
}

// proposedWithoutDefaults is the row that an upsert proposes, row, with NULL at the position of each
// column whose default the insert computed, as defaults gives them: the planted bug
// excludedNoDefault.
func proposedWithoutDefaults(row []*s4qlpb.Value, defaults []*s4qlpb.Expression) []*s4qlpb.Value {
	proposed := slices.Clone(row)
	for position, d := range defaults {
		if d != nil {
			proposed[position] = null()
		}
	}
	return proposed
}

// compareByLength compares two text or two blob values by byte length first, breaking ties
// bytewise: the planted bug maxByLength.
func compareByLength(a, b *s4qlpb.Value) int {
	if a.HasText() {
		ta, tb := a.GetText(), b.GetText()
		if c := cmp.Compare(len(ta), len(tb)); c != 0 {
			return c
		}
		return strings.Compare(ta, tb)
	}
	ba, bb := a.GetBlob(), b.GetBlob()
	if c := cmp.Compare(len(ba), len(bb)); c != 0 {
		return c
	}
	return bytes.Compare(ba, bb)
}

// overwriteValue copies src into dst in place, reusing *blobBuf for blobs, to model a row buffer
// reused across scan iterations for the planted bug aggNoCopyWinner.
func overwriteValue(dst, src *s4qlpb.Value, blobBuf *[]byte) {
	switch src.WhichKind() {
	case s4qlpb.Value_Integer_case:
		dst.SetInteger(src.GetInteger())
	case s4qlpb.Value_Real_case:
		dst.SetReal(src.GetReal())
	case s4qlpb.Value_Text_case:
		dst.SetText(src.GetText())
	case s4qlpb.Value_Blob_case:
		*blobBuf = append((*blobBuf)[:0], src.GetBlob()...)
		dst.SetBlob(*blobBuf)
	case s4qlpb.Value_Null_case:
		dst.SetNull(&s4qlpb.Null{})
	}
}

// advanceGroupKey pairs each input with the row supplying its key.
// Keep the two separate so an aggregate over the key itself still sees
// the original input. The final row keeps its own key.
func advanceGroupKey(rows iter.Seq2[[]*s4qlpb.Value, error]) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var last []*s4qlpb.Value
		for row, err := range rows {
			if err != nil {
				yield(nil, err)
				return
			}
			if last != nil {
				if !yield(append(last, row...), nil) {
					return
				}
			}
			last = slices.Clone(row)
		}
		if last != nil {
			yield(append(last, last...), nil)
		}
	}
}

// advancedKeys gives the rows of its source as [advanceGroupKey] does.
type advancedKeys struct{ source }

func (a *advancedKeys) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return advanceGroupKey(a.source.rows(ctx))
}

// havingAfterLimit takes the first n groups before dropping those that fail HAVING.
type havingAfterLimit struct {
	*aggregate
	n int64
}

func (h *havingAfterLimit) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		a := *h.aggregate
		a.having.group = nil
		first := limit{src: &a, n: h.n}
		for row, err := range first.rows(ctx) {
			if err == nil {
				var ok bool
				ok, err = h.passesHaving(h.having.group, row)
				if err == nil && !ok {
					continue
				}
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
}

// groupAhead loses a pending result if the next group fails.
type groupAhead struct{ source }

func (g *groupAhead) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		var pending []*s4qlpb.Value
		for row, err := range g.source.rows(ctx) {
			if err != nil {
				yield(nil, err)
				return
			}
			if pending != nil && !yield(pending, nil) {
				return
			}
			pending = row
		}
		if pending != nil {
			yield(pending, nil)
		}
	}
}

// uncharged gives its spool a budget of its own, and usage the numbers that the event names: the
// planted bug joinUncharged.
type uncharged struct {
	*spooledGroups
	usage *core.SpoolUsage
}

func (u *uncharged) rows(ctx context.Context) iter.Seq2[[]*s4qlpb.Value, error] {
	return func(yield func([]*s4qlpb.Value, error) bool) {
		own := &core.SpoolUsage{}
		g := *u.spooledGroups
		g.usage = own
		g.rows(ctx)(func(row []*s4qlpb.Value, err error) bool {
			u.usage.Used, u.usage.Rows, u.usage.Bytes = own.Used, own.Rows, own.Bytes
			return yield(row, err)
		})
		u.usage.Used, u.usage.Rows, u.usage.Bytes = own.Used, own.Rows, own.Bytes
	}
}

// holds reports whether the pair row passes the conditions of f. With the planted bug joinNullEquals, a
// condition that supplies the lookup holds for two columns that are both NULL.
func (j *nestedLoop) holds(f *filter, row []*s4qlpb.Value) (bool, error) {
	if !j.bugs.joinNullEquals {
		return f.holds(row)
	}
	width := len(j.outer.table.GetColumns())
	for _, c := range f.conditions {
		if c.paired && row[c.position].HasNull() && row[c.pair].HasNull() {
			at := [2]int{min(c.position, c.pair), max(c.position, c.pair)}
			serves := false
			for i, p := range j.probes {
				serves = serves || at == [2]int{p.outer, width + j.constraints[i].position}
			}
			if serves {
				continue
			}
		}
		ok, err := c.holds(row, f.limit)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// nullsBefore reports whether the outer row of the loop has the row of NULLs of the join before it.
func (j *nestedLoop) nullsBefore(outer []*s4qlpb.Value) bool {
	return j.before != nil && len(primaryKey(j.before.inner.table)) > 0 && outer[j.before.width()+primaryKey(j.before.inner.table)[0]].HasNull()
}

// shifted gives the position of the outer column that supplies a lookup of the loop j. With the planted
// bug chainProbeShifted, it is the column of the table right before it that has the place and the type of
// the column at the position outer in its own table.
func (b *bugs) shifted(j *nestedLoop, outer int) int {
	if !b.chainProbeShifted || j.before == nil {
		return outer
	}
	at := outer
	for _, l := range j.loops() {
		if outer >= l.width() {
			at = outer - l.width()
		}
	}
	columns, before := j.outer.table.GetColumns(), j.before.width()
	if to := before + at; to < len(columns) && columns[to].GetType() == columns[outer].GetType() {
		return to
	}
	return outer
}

// plantedClock is what [moment.env] does to the clock of a statement of the engine with a planted bug
// of the time, or nil.
func (e *Engine) plantedClock() func(now func() time.Time) func() time.Time {
	var change func(at time.Time) time.Time
	switch b := e.bugs; {
	case b.timePerExpression:
		return func(func() time.Time) func() time.Time { return e.host.Wall }
	case b.timeKept:
		return func(now func() time.Time) func() time.Time {
			return func() time.Time { return e.keptTime("", now) }
		}
	case b.timeLocal:
		change = func(at time.Time) time.Time { return at.Add(2 * time.Hour) }
	case b.timeRounded:
		change = func(at time.Time) time.Time { return at.Round(time.Second) }
	case b.timeWholeSeconds:
		change = func(at time.Time) time.Time { return at.Truncate(time.Second) }
	default:
		return nil
	}
	return func(now func() time.Time) func() time.Time {
		return func() time.Time { return change(now()) }
	}
}

// keptTime is the time that now gave at the first call for the key.
func (e *Engine) keptTime(key any, now func() time.Time) time.Time {
	type timeOf struct{ key any }
	at, ok := e.kept.Load(timeOf{key})
	if !ok {
		at, _ = e.kept.LoadOrStore(timeOf{key}, now())
	}
	return at.(time.Time)
}

// plantTime gives the statement of r, in the transaction of the connection, the time of the first
// statement of the transaction: the planted bug timeOfTx.
func (c *Conn) plantTime(r *report) {
	if c.e.bugs.timeOfTx {
		r.moment.at, r.moment.read = c.e.keptTime(c.tx, r.moment.now), true
	}
}

// timeForms makes the bugs of what a form gives: timeWithDate and timeYearUnsigned.
func (b bugs) timeForms(e stmt.Expression) stmt.Expression {
	if e.Kind == stmt.ExprCall && e.Function == stmt.FuncTime && b.timeWithDate {
		e.Function = stmt.FuncDatetime
	}
	if e.Kind == stmt.ExprCall && e.Function == stmt.FuncDate && b.timeYearUnsigned {
		// iif(date() < '0', '-' || substr(date(), 3), date())
		value := func(v stmt.Value) stmt.Expression {
			return stmt.Expression{Kind: stmt.ExprValue, Value: v, Span: e.Span}
		}
		node := func(kind stmt.ExpressionKind, f stmt.Function, o ...stmt.Expression) stmt.Expression {
			return stmt.Expression{Kind: kind, Function: f, Operands: o, Span: e.Span}
		}
		before := node(stmt.ExprCompare, 0, e, value(stmt.Text("0")))
		before.Operator = stmt.OpLess
		short := node(stmt.ExprConcat, 0, value(stmt.Text("-")), node(stmt.ExprCall, stmt.FuncSubstr, e, value(stmt.Integer(3))))
		return node(stmt.ExprCall, stmt.FuncIif, before, short, e)
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		e.Operands[i] = b.timeForms(o)
	}
	return e
}

// timeFormsOf changes the expressions of the statement s, but for its defaults, as [bugs.timeForms] does.
func (b bugs) timeFormsOf(s stmt.Statement) {
	if !b.timeWithDate && !b.timeYearUnsigned {
		return
	}
	of := func(e *stmt.Expression) { *e = b.timeForms(*e) }
	conditions := func(cs []stmt.Condition) {
		for i := range cs {
			of(&cs[i].Expression)
			of(&cs[i].Tested.Expression)
			of(&cs[i].Value.Expression)
			for k := range cs[i].List {
				of(&cs[i].List[k].Expression)
			}
		}
	}
	set := func(as []stmt.Assignment) {
		for i := range as {
			of(&as[i].Value.Expression)
		}
	}
	var query func(q *stmt.Select)
	query = func(q *stmt.Select) {
		for i := range q.Results {
			of(&q.Results[i].Value.Expression)
		}
		for _, j := range q.Joins {
			conditions(j.On)
		}
		conditions(q.Where)
		for i := range q.Having {
			of(&q.Having[i])
		}
		for i := range q.Subqueries {
			query(&q.Subqueries[i])
		}
	}
	switch s := s.(type) {
	case *stmt.Select:
		query(s)
	case *stmt.Insert:
		for _, row := range s.Rows() {
			for i := range row {
				of(&row[i].Expression)
			}
		}
		set(s.Conflict.Set)
		conditions(s.Conflict.Where)
	case *stmt.Update:
		set(s.Set)
		conditions(s.Where)
		for i := range s.Subqueries {
			query(&s.Subqueries[i])
		}
	case *stmt.Delete:
		conditions(s.Where)
		for i := range s.Subqueries {
			query(&s.Subqueries[i])
		}
	}
}

// frozenTime is the expression e of a default with the value that env gives in place of each call that
// reads the time: the planted bug timeDefaultFrozen.
func frozenTime(e stmt.Expression, limit int, env expr.Env) (stmt.Expression, error) {
	if e.Kind == stmt.ExprCall && e.Function.Current() {
		bound, err := bindExpression(&s4qlpb.CreateTable{}, nil, e, nil, limit, env)
		if err != nil {
			return e, err
		}
		v, err := bound.Eval(nil)
		if err != nil {
			return e, fromExpr(err)
		}
		e = stmt.Expression{Kind: stmt.ExprValue, Value: stmt.Text(v.Proto().GetText()), Span: e.Span}
		switch p := v.Proto(); p.WhichKind() {
		case s4qlpb.Value_Integer_case:
			e.Value = stmt.Integer(p.GetInteger())
		case s4qlpb.Value_Real_case:
			e.Value = stmt.Real(p.GetReal())
		}
		return e, nil
	}
	e.Operands = slices.Clone(e.Operands)
	for i, o := range e.Operands {
		var err error
		if e.Operands[i], err = frozenTime(o, limit, env); err != nil {
			return e, err
		}
	}
	return e, nil
}

// either tests the sides of the OR c on the row, as [condition.either] does, with one of the bugs of b
// planted that change what an OR gives.
func (b *bugs) either(c condition, row []*s4qlpb.Value, limit int) (bool, error) {
	var ok bool
	var lost error
	for i, side := range c.sides {
		if b.orFlat {
			for j := range side {
				if ok != (j > 0) {
					// A true value ends an OR, and a false one an AND.
					continue
				}
				var err error
				if ok, err = all(side[j:j+1], row, limit); err != nil {
					return false, err
				}
			}
			continue
		}
		held, err := all(side, row, limit)
		if last := c.sides[len(c.sides)-1]; b.orLastFilters && held && i == 0 && len(last) > 1 {
			held, err = all(last[len(last)-1:], row, limit)
		}
		switch {
		case err != nil && b.orErrorLost:
			lost = cmp.Or(lost, err)
		case err != nil:
			return false, err
		case b.orBothSides:
			ok = ok || held
		case held:
			return true, nil
		}
		first := side[0]
		if b.orNullEnds && first.position >= 0 && first.position < len(row) && row[first.position].HasNull() && first.op != stmt.OpIsNull && first.op != stmt.OpIsNotNull {
			return false, nil
		}
		if b.orFalseEnds && slices.ContainsFunc(side, func(c condition) bool { return c.once && c.first == nil && !c.outcome }) {
			return false, nil
		}
	}
	return ok, lost
}

// serving gives the conditions, and those of the first side of each OR whose values are known: the
// planted bug orServes.
func (b bugs) serving(conditions []condition) []condition {
	if !b.orServes {
		return conditions
	}
	served := slices.Clone(conditions)
	for _, c := range conditions {
		if c.sides != nil {
			served = append(served, slices.DeleteFunc(slices.Clone(c.sides[0]), func(c condition) bool {
				return c.position < 0 || c.value == nil && c.op != stmt.OpIsNull && c.op != stmt.OpIsNotNull
			})...)
		}
	}
	return served
}

// eager computes what the conditions inside each OR compute once, whatever reaches them: the planted
// bug orEager.
func (b bugs) eager(conditions []condition) error {
	if !b.orEager {
		return nil
	}
	for _, c := range conditions {
		for _, side := range c.sides {
			for i := range side {
				if side[i].sides != nil {
					if err := b.eager(side[i : i+1]); err != nil {
						return err
					}
				}
				if side[i].first == nil {
					continue
				}
				if err := side[i].first(); err != nil {
					return err
				}
				side[i].first = nil
			}
		}
	}
	return nil
}

// ofOr gives b if a bug is planted that [bugs.either] knows, and nil otherwise.
func (b bugs) ofOr() *bugs {
	if b.orFlat || b.orBothSides || b.orErrorLost || b.orNullEnds || b.orFalseEnds || b.orLastFilters || b.orOuterLoop {
		return &b
	}
	return nil
}

// order gives the ORDER BY o of the projection p of the table t as the planted bugs nameFromZero,
// nameValuePosition, nameTableColumns, and nameOrderColumn read it.
func (b nameBugs) order(p *Project, o *Order, t *s4qlpb.CreateTable) *Order {
	if !b.nameFromZero && !b.nameValuePosition && !b.nameTableColumns && !b.nameOrderColumn {
		return o
	}
	order := *o
	order.Columns = slices.Clone(o.Columns)
	of := columnPositions(t)
	for i := range order.Columns {
		c := &order.Columns[i]
		if c.Group > 0 || c.Expression.Present() || c.Result == 0 && c.Position <= 0 {
			continue
		}
		position := c.Column.Raw != "" && c.Column.Raw[0] >= '0' && c.Column.Raw[0] <= '9'
		switch {
		case b.nameFromZero && position && c.Position > 0:
			c.Position++
		case b.nameFromZero && position && c.Result < len(p.Results) && !p.Results[c.Result].Star:
			c.Result++
		case b.nameTableColumns && position:
			at := max(c.Position, c.Result)
			if at > len(t.GetColumns()) {
				continue
			}
			table, name, joined := strings.Cut(t.GetColumns()[at-1].GetName(), "\x00")
			if !joined {
				table, name = "", table
			}
			c.Position, c.Result, c.Column = 0, 0, stmt.Name{Qualifier: table, Value: name, Raw: name, Offset: c.Column.Offset}
		case b.nameValuePosition && !position && c.Result > 0:
			n, ok := p.Results[c.Result-1].Value.(*Integer)
			if ok && n.Value > 0 && n.Value <= int64(len(p.Results)) && !starBefore(p, int(n.Value)) && !p.Results[n.Value-1].Star {
				c.Result = int(n.Value)
			}
		case b.nameOrderColumn && !position && c.Result > 0:
			if _, ok := of[c.Column.Fold()]; ok {
				c.Result = 0
			}
		}
	}
	return &order
}

// listed gives the result columns that the term c of ORDER BY can stand for as the planted bugs
// nameStarOne and nameStarLast read them.
func (b nameBugs) listed(list []listed, c OrderColumn) []listed {
	switch {
	case b.nameStarOne && c.Position > 0:
		var ones []listed
		for i, l := range list {
			if l.result > 0 || i == 0 || list[i-1].result > 0 {
				ones = append(ones, l)
			}
		}
		return ones
	case b.nameStarLast && c.Position == 0:
		// A column keeps its place in the list, which only its position reads.
		return slices.SortedStableFunc(slices.Values(list), func(x, y listed) int { return cmp.Compare(min(y.result, 1), min(x.result, 1)) })
	}
	return list
}

// firstOf gives the position of the first column in of that has the name n in some table: the planted bug nameAmbiguous.
func firstOf(of map[string]int, n stmt.Name) int {
	first := -1
	for name, position := range of {
		if strings.HasSuffix(name, "\x00"+n.Fold()) && !strings.HasPrefix(name, "\x00") && (first < 0 || position < first) {
			first = position
		}
	}
	return first
}

// onFirst gives the conditions where with those of ON before those of WHERE, and what puts them back in
// their order: the planted bug nameOnFirst.
func (b nameBugs) onFirst(where []Condition) ([]Condition, func([]condition) []condition) {
	if !b.nameOnFirst {
		return where, func(cs []condition) []condition { return cs }
	}
	var order []int
	for _, on := range []bool{true, false} {
		for i, c := range where {
			if c.On == on {
				order = append(order, i)
			}
		}
	}
	turned := make([]Condition, len(where))
	for i, at := range order {
		turned[i] = where[at]
	}
	return turned, func(cs []condition) []condition {
		back := make([]condition, len(cs))
		for i, at := range order {
			back[at] = cs[i]
		}
		return back
	}
}

// repeated gives the rows of the filter f as the planted bugs inDuplicates and inValueOrder do.
func (b *bugs) repeated(f *filter, rows iter.Seq2[[]*s4qlpb.Value, error]) iter.Seq2[[]*s4qlpb.Value, error] {
	if b == nil {
		return rows
	}
	// given are the places at which the subquery of the condition c gives the value of the row.
	given := func(c condition, row []*s4qlpb.Value) []int {
		if c.set == nil || c.set.not || c.set.values == nil || c.position < 0 {
			return nil
		}
		x, err := protoScalar(cloneValue(row[c.position]))
		if err != nil {
			return nil
		}
		return c.set.values.places[x]
	}
	return func(yield func([]*s4qlpb.Value, error) bool) {
		type placed struct {
			row []*s4qlpb.Value
			at  int
		}
		var held []placed
		var failed error
		for row, err := range rows {
			if err != nil {
				failed = err
				break
			}
			times, at := 1, 0
			for _, c := range f.conditions {
				if places := given(c, row); places != nil {
					times, at = times*len(places), places[0]
				}
			}
			if b.inValueOrder {
				held = append(held, placed{row: slices.Clone(row), at: at})
				continue
			}
			for range times {
				if !yield(row, nil) {
					return
				}
			}
		}
		slices.SortStableFunc(held, func(a, b placed) int { return cmp.Compare(a.at, b.at) })
		for _, p := range held {
			if !yield(p.row, nil) {
				return
			}
		}
		if failed != nil {
			yield(nil, failed)
		}
	}
}

// ofRepeated gives b if a bug is planted that [bugs.repeated] knows, and nil otherwise.
func (b bugs) ofRepeated() *bugs {
	if b.inDuplicates || b.inValueOrder {
		return &b
	}
	return nil
}

// keepSet gives the values of the subquery of IN in the last time that its text was run, for the planted bug
// inKept, and keeps the values that it has now.
func (b bugs) keepSet(e *Engine, in *inner) {
	if !b.inKept || e == nil {
		return
	}
	key := fmt.Sprint(in.number, "\n", Format(in.query))
	now := in.set.values
	if kept, ok := e.kept.Load(key); ok {
		in.set.values = kept.(*valueSet)
	}
	e.kept.Store(key, now)
}

// like is LIKE with one of the bugs of b planted that change what it gives, or nil for [expr.Like].
func (b bugs) like() expr.LikeFunc {
	// with gives a text changed by f, and any other value as it is.
	with := func(v expr.Value, f func(string) string) (expr.Value, error) {
		text, ok := v.Text()
		if !ok {
			return v, nil
		}
		return expr.ValueOf(s4qlpb.Value_builder{Text: new(f(text))}.Build())
	}
	// changing gives LIKE of the operands with their texts changed: x and the escape by f, and the pattern
	// by pattern, which gets the escape too.
	changing := func(f func(string) string, change func(pattern, escape string) string) expr.LikeFunc {
		return func(x, pattern, escape expr.Value, escapes bool) (expr.Value, error) {
			e, _ := escape.Text()
			x, errX := with(x, f)
			pattern, errP := with(pattern, func(p string) string { return change(p, e) })
			escape, errE := with(escape, f)
			if err := cmp.Or(errX, errP, errE); err != nil {
				return expr.Value{}, err
			}
			return expr.Like(x, pattern, escape, escapes)
		}
	}
	each := func(f func(string) string) expr.LikeFunc {
		return changing(f, func(p, _ string) string { return f(p) })
	}
	same := func(s string) string { return s }
	// giving gives what LIKE gives, changed by f where it does not fail.
	giving := func(f func(x, pattern, v expr.Value) bool) expr.LikeFunc {
		return func(x, pattern, escape expr.Value, escapes bool) (expr.Value, error) {
			v, err := expr.Like(x, pattern, escape, escapes)
			if err == nil && f(x, pattern, v) {
				return expr.ValueOf(s4qlpb.Value_builder{Integer: new(int64(0))}.Build())
			}
			return v, err
		}
	}
	number := func(v expr.Value) bool { return v.Type() == expr.TypeInteger || v.Type() == expr.TypeReal }
	switch {
	case b.likeCase:
		// A capital letter becomes a character that no other one matches.
		return each(func(s string) string {
			return strings.Map(func(r rune) rune {
				if 'A' <= r && r <= 'Z' {
					return 0xE000 + r
				}
				return r
			}, s)
		})
	case b.likeFoldsAll:
		return each(strings.ToLower)
	case b.likeByte:
		// Each byte becomes the character of its number.
		return each(func(s string) string {
			var runes []rune
			for i := range len(s) {
				runes = append(runes, rune(s[i]))
			}
			return string(runes)
		})
	case b.likePercentOne:
		return changing(same, func(pattern, escape string) string {
			var text strings.Builder
			for i, r := range pattern {
				if r == '%' && escape != "%" && escape != "_" && (escape == "" || !strings.HasSuffix(pattern[:i], escape)) {
					text.WriteByte('_')
				}
				text.WriteRune(r)
			}
			return text.String()
		})
	case b.likePrefix:
		return changing(same, func(pattern, escape string) string {
			if escape == "%" || escape != "" && strings.HasSuffix(pattern, escape) {
				return pattern
			}
			return pattern + "%"
		})
	case b.likeSwapped:
		return func(x, pattern, escape expr.Value, escapes bool) (expr.Value, error) {
			return expr.Like(pattern, x, escape, escapes)
		}
	case b.likeEscapeIgnored:
		return func(x, pattern, _ expr.Value, _ bool) (expr.Value, error) {
			return expr.Like(x, pattern, expr.Value{}, false)
		}
	case b.likeEscapeAny:
		return func(x, pattern, escape expr.Value, escapes bool) (expr.Value, error) {
			v, err := expr.Like(x, pattern, escape, escapes)
			if errors.Is(err, expr.ErrLikeEscape) {
				return expr.Like(x, pattern, expr.Value{}, false)
			}
			return v, err
		}
	case b.likeNullFalse:
		return giving(func(_, _, v expr.Value) bool { return v.Null() })
	case b.likeNumber:
		return giving(func(x, pattern, v expr.Value) bool { return !v.Null() && (number(x) || number(pattern)) })
	}
	return nil
}

// firstHeld gives those of the indexes with the names whose first column is the one at the position of the table
// t, or nil, for the planted bug dropFirstHeld.
func firstHeld(ctx context.Context, r reader, t *s4qlpb.CreateTable, position int, names []string) ([]string, error) {
	indexes, err := r.indexes(ctx, t.GetTable())
	if err != nil {
		return nil, err
	}
	var held []string
	for _, ix := range indexes {
		if slices.Contains(names, ix.GetIndex()) && ix.GetColumns()[0].GetColumn() == uint32(position) {
			held = append(held, ix.GetIndex())
		}
	}
	return held, nil
}

// plantShapes changes the shapes of the rows of v for the planted bugs of the order of the errors of an insert.
func (b bugs) plantShapes(v *Values, shapes []stmt.RowShape) {
	var casts func(e stmt.Expression) bool
	casts = func(e stmt.Expression) bool {
		return e.Kind == stmt.ExprCall && e.Function.Cast() != 0 || slices.ContainsFunc(e.Operands, casts)
	}
	for i, row := range v.Rows {
		s := &shapes[i]
		switch {
		case b.insertCastJoins:
			s.Cast = false
		case b.insertCastInside:
			s.Cast = slices.ContainsFunc(row, func(e Expr) bool {
				a, ok := e.(*Arithmetic)
				return ok && casts(a.Expression)
			})
		case b.insertWidthsLate:
			s.Cast = true
		}
	}
}

// zeroBugs are the planted bugs of 0.0 and -0.0.
type zeroBugs struct {
	// negativeInserted, negativeDefault, negativeSelected, negativeUpdated, and negativeUpserted store a -0.0 in a
	// REAL column: of VALUES, of a DEFAULT, of the select of an insert, of SET, and of DO UPDATE.
	negativeInserted, negativeDefault, negativeSelected, negativeUpdated, negativeUpserted bool
	// groupZeroFirst, extremumZeroFirst, distinctZeroFirst, and unionZeroFirst give the first of the two zeros that meet in
	// a term of GROUP BY, in a min or max, in a DISTINCT, and in a UNION.
	groupZeroFirst, extremumZeroFirst, distinctZeroFirst, unionZeroFirst bool
	// tiesZeroFirst, limitZeroFirst, and numbersZeroFirst give the rows that tie with both zeros in the order in which they
	// come: those of the statement, those that a LIMIT takes from a tie, and those that a row_number numbers.
	tiesZeroFirst, limitZeroFirst, numbersZeroFirst bool
	// limitZeroHeld looks at the zeros of the rows that a sort under a LIMIT holds in the end, and at none of those that it leaves out.
	limitZeroHeld bool
	// groupTiesZeroFirst does so for groups that tie in an ORDER BY of a min or a max.
	groupTiesZeroFirst bool
	// openZeroEager fails for a group with both zeros also where nothing shows which of them it has.
	openZeroEager bool
	// storedSigned takes a stored REAL for one that can be -0.0, where the rules ask whether rows that tie can differ.
	storedSigned bool
}
