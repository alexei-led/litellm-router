from depots import NAME

def report_label(row):
    return NAME[row["depot"]] + ":" + row["state"] + ":" + row["id"]
