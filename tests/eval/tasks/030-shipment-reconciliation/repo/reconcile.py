from keep import exception_candidates
from labels import report_label
from output import sorted_report

def exceptions(rows):
    included = exception_candidates(rows)
    return sorted_report([report_label(row) for row in included])
