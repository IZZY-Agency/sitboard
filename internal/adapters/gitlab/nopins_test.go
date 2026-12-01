package gitlab

// mainQuery2 is the query main's buildIssuesQuery(2) built (b58dea52): a
// call with no pins is still byte for byte that (TestNoPinsChangeNothing).
const mainQuery2 = "query($p0:ID!,$p1:ID!){currentUser{webUrl} p0:project(fullPath:$p0){...I} p1:project(fullPath:$p1){...I} } " +
	"fragment I on Project{webUrl issuesEnabled issues(state:opened,sort:UPDATED_DESC,first:30){count nodes{iid title updatedAt milestone{title dueDate} labels(first:5){nodes{title}}}}}"
