from key import key

def checkpoint(store, project, job, cursor):
    store[key(project, job)] = cursor
